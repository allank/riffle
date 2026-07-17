package store

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/allank/riffle/internal/vector"
)

// ErrUnsupportedVersion is returned by Open/readFrom when a file's stored
// format version doesn't match the version this build knows how to read.
// Callers treat this the same as a missing index (os.ErrNotExist) — it
// triggers a full reindex rather than a hard failure, since the most
// common cause is an index built by an older or newer Riffle binary
// (including one using a different embedding model, since Version 2 is
// where the Model field was introduced).
var ErrUnsupportedVersion = errors.New("index format version unsupported")

type Node struct {
	RelPath    string
	MerkleHash [32]byte
	VectorID   uint32
	MTime      int64
}

type Store struct {
	Header  Header
	ExtList []string
	// Model identifies the embedding model that produced this index's
	// vectors (see embedder.ModelName). Compared against the running
	// binary's model on load to detect a model change.
	Model   string
	Nodes   []Node
	Vector  vector.Index
	root    string
	pathMap map[string]int
}

func New(root string, exts []string) *Store {
	return &Store{
		Header: Header{
			Magic:   Magic,
			Version: Version,
		},
		ExtList: exts,
		root:    root,
		pathMap: make(map[string]int),
	}
}

func (s *Store) AddNode(n Node) {
	s.Nodes = append(s.Nodes, n)
	s.Header.DirCount = uint32(len(s.Nodes))
	if s.pathMap == nil {
		s.pathMap = make(map[string]int)
	}
	s.pathMap[n.RelPath] = len(s.Nodes) - 1
}

func (s *Store) SetRootHash(h [32]byte) { s.Header.RootHash = h }

func (s *Store) SetModel(name string) { s.Model = name }

// ModelMismatch reports whether this store's vectors were produced by a
// different embedding model than currentModel. Callers use this to decide
// whether an existing index is safe to build on incrementally, or query
// against at all — see ADR-0002.
func (s *Store) ModelMismatch(currentModel string) bool {
	return s != nil && s.Model != currentModel
}

func (s *Store) NodeByPath(relPath string) (Node, bool) {
	if s.pathMap == nil {
		return Node{}, false
	}
	idx, ok := s.pathMap[relPath]
	if !ok {
		return Node{}, false
	}
	return s.Nodes[idx], true
}

// Save writes the store atomically to path (writes to path+".tmp", then renames).
func (s *Store) Save(path string) error {
	s.Header.BuildTime = time.Now().Unix()
	s.Header.DirCount = uint32(len(s.Nodes))

	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer func() { os.Remove(tmp) }()

	if err := s.writeTo(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Store) writeTo(w io.Writer) error {
	if err := binary.Write(w, binary.LittleEndian, s.Header); err != nil {
		return fmt.Errorf("write header: %w", err)
	}
	if err := binary.Write(w, binary.LittleEndian, uint8(len(s.ExtList))); err != nil {
		return err
	}
	for _, e := range s.ExtList {
		b := []byte(e)
		if err := binary.Write(w, binary.LittleEndian, uint16(len(b))); err != nil {
			return err
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	modelBytes := []byte(s.Model)
	if err := binary.Write(w, binary.LittleEndian, uint16(len(modelBytes))); err != nil {
		return err
	}
	if _, err := w.Write(modelBytes); err != nil {
		return err
	}
	for _, n := range s.Nodes {
		ph := sha256.Sum256([]byte(n.RelPath))
		entry := NodeEntry{
			PathHash:   ph,
			MerkleHash: n.MerkleHash,
			VectorID:   n.VectorID,
			MTime:      n.MTime,
			PathOffset: uint32(len(n.RelPath)),
		}
		if err := binary.Write(w, binary.LittleEndian, entry); err != nil {
			return fmt.Errorf("write node: %w", err)
		}
		if _, err := w.Write([]byte(n.RelPath)); err != nil {
			return err
		}
	}
	if s.Vector != nil {
		return s.Vector.Save(w)
	}
	return nil
}

// Open reads an index file. Pass a pre-constructed vector.Index to load into.
func Open(path string, idx vector.Index) (*Store, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readFrom(f, idx)
}

func readFrom(r io.Reader, idx vector.Index) (*Store, error) {
	s := &Store{
		pathMap: make(map[string]int),
	}
	if err := binary.Read(r, binary.LittleEndian, &s.Header); err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	if s.Header.Magic != Magic {
		return nil, fmt.Errorf("invalid magic bytes")
	}
	if s.Header.Version != Version {
		return nil, fmt.Errorf("%w: file is version %d, this build reads version %d", ErrUnsupportedVersion, s.Header.Version, Version)
	}
	var extCount uint8
	if err := binary.Read(r, binary.LittleEndian, &extCount); err != nil {
		return nil, err
	}
	s.ExtList = make([]string, extCount)
	for i := range s.ExtList {
		var l uint16
		if err := binary.Read(r, binary.LittleEndian, &l); err != nil {
			return nil, err
		}
		buf := make([]byte, l)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		s.ExtList[i] = string(buf)
	}
	var modelLen uint16
	if err := binary.Read(r, binary.LittleEndian, &modelLen); err != nil {
		return nil, err
	}
	modelBuf := make([]byte, modelLen)
	if _, err := io.ReadFull(r, modelBuf); err != nil {
		return nil, err
	}
	s.Model = string(modelBuf)
	s.Nodes = make([]Node, s.Header.DirCount)
	for i := range s.Nodes {
		var entry NodeEntry
		if err := binary.Read(r, binary.LittleEndian, &entry); err != nil {
			return nil, fmt.Errorf("read node %d: %w", i, err)
		}
		pathBytes := make([]byte, entry.PathOffset)
		if _, err := io.ReadFull(r, pathBytes); err != nil {
			return nil, err
		}
		s.Nodes[i] = Node{
			RelPath:    string(pathBytes),
			MerkleHash: entry.MerkleHash,
			VectorID:   entry.VectorID,
			MTime:      entry.MTime,
		}
		s.pathMap[s.Nodes[i].RelPath] = i
	}
	if idx != nil {
		if err := idx.Load(r); err != nil {
			return nil, fmt.Errorf("load vector index: %w", err)
		}
		s.Vector = idx
	}
	return s, nil
}
