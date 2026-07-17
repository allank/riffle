package embedder

// A hand-written, CGo-free forward pass for the BERT-family architecture
// used by BAAI/bge-small-en-v1.5: 12 layers, hidden size 384, 12 attention
// heads, intermediate size 1536, exact (erf-based) GELU, post-LN residual
// blocks. Weights load directly from the model's safetensors file.
// Sentence embedding is the [CLS] token (position 0) of the final hidden
// state, L2-normalized — BGE's documented pooling method, not the BERT
// pooler head.
//
// Ported from the verified spike at ../onnx_test/inference/bge_bench
// (cosine similarity 1.000000 against ONNX Runtime's output across a
// representative test set). See docs/adr/0002-pure-go-bge-small-inference.md.

import (
	"fmt"
	"math"

	"github.com/allank/riffle/internal/safetensors"
	"gonum.org/v1/gonum/mat"
)

const (
	bertHiddenSize       = 384
	bertNumLayers        = 12
	bertNumHeads         = 12
	bertHeadDim          = bertHiddenSize / bertNumHeads
	bertIntermediateSize = 1536
	bertLayerNormEps     = 1e-12
)

type bertLayerWeights struct {
	qW, kW, vW               *mat.Dense
	qB, kB, vB                []float64
	attnOutW                  *mat.Dense
	attnOutB                  []float64
	attnLNWeight, attnLNBias  []float64
	interW                    *mat.Dense
	interB                    []float64
	outW                      *mat.Dense
	outB                      []float64
	outLNWeight, outLNBias    []float64
}

// bertModel holds BGE-small's weights loaded into gonum matrices.
type bertModel struct {
	wordEmb, posEmb, typeEmb *mat.Dense
	embLNWeight, embLNBias   []float64
	layers                   [bertNumLayers]bertLayerWeights
}

type bertLoader struct {
	f   *safetensors.File
	err error
}

func (l *bertLoader) dense(name string, rows, cols int) *mat.Dense {
	if l.err != nil {
		return nil
	}
	data, err := l.f.F32(name)
	if err != nil {
		l.err = err
		return nil
	}
	if len(data) != rows*cols {
		l.err = fmt.Errorf("bert: tensor %q has %d elements, want %d (%dx%d)", name, len(data), rows*cols, rows, cols)
		return nil
	}
	d64 := make([]float64, len(data))
	for i, v := range data {
		d64[i] = float64(v)
	}
	return mat.NewDense(rows, cols, d64)
}

func (l *bertLoader) vec(name string, n int) []float64 {
	if l.err != nil {
		return nil
	}
	data, err := l.f.F32(name)
	if err != nil {
		l.err = err
		return nil
	}
	if len(data) != n {
		l.err = fmt.Errorf("bert: tensor %q has %d elements, want %d", name, len(data), n)
		return nil
	}
	out := make([]float64, n)
	for i, v := range data {
		out[i] = float64(v)
	}
	return out
}

// loadBertModel reads a BGE-small-en-v1.5 safetensors file (already parsed)
// and prepares it for pure-Go inference.
func loadBertModel(f *safetensors.File) (*bertModel, error) {
	l := &bertLoader{f: f}
	m := &bertModel{}

	m.wordEmb = l.dense("embeddings.word_embeddings.weight", 30522, bertHiddenSize)
	m.posEmb = l.dense("embeddings.position_embeddings.weight", 512, bertHiddenSize)
	m.typeEmb = l.dense("embeddings.token_type_embeddings.weight", 2, bertHiddenSize)
	m.embLNWeight = l.vec("embeddings.LayerNorm.weight", bertHiddenSize)
	m.embLNBias = l.vec("embeddings.LayerNorm.bias", bertHiddenSize)

	for i := 0; i < bertNumLayers; i++ {
		p := fmt.Sprintf("encoder.layer.%d.", i)
		lw := &m.layers[i]
		lw.qW = l.dense(p+"attention.self.query.weight", bertHiddenSize, bertHiddenSize)
		lw.qB = l.vec(p+"attention.self.query.bias", bertHiddenSize)
		lw.kW = l.dense(p+"attention.self.key.weight", bertHiddenSize, bertHiddenSize)
		lw.kB = l.vec(p+"attention.self.key.bias", bertHiddenSize)
		lw.vW = l.dense(p+"attention.self.value.weight", bertHiddenSize, bertHiddenSize)
		lw.vB = l.vec(p+"attention.self.value.bias", bertHiddenSize)
		lw.attnOutW = l.dense(p+"attention.output.dense.weight", bertHiddenSize, bertHiddenSize)
		lw.attnOutB = l.vec(p+"attention.output.dense.bias", bertHiddenSize)
		lw.attnLNWeight = l.vec(p+"attention.output.LayerNorm.weight", bertHiddenSize)
		lw.attnLNBias = l.vec(p+"attention.output.LayerNorm.bias", bertHiddenSize)
		lw.interW = l.dense(p+"intermediate.dense.weight", bertIntermediateSize, bertHiddenSize)
		lw.interB = l.vec(p+"intermediate.dense.bias", bertIntermediateSize)
		lw.outW = l.dense(p+"output.dense.weight", bertHiddenSize, bertIntermediateSize)
		lw.outB = l.vec(p+"output.dense.bias", bertHiddenSize)
		lw.outLNWeight = l.vec(p+"output.LayerNorm.weight", bertHiddenSize)
		lw.outLNBias = l.vec(p+"output.LayerNorm.bias", bertHiddenSize)
	}
	if l.err != nil {
		return nil, l.err
	}
	return m, nil
}

// embed runs the full forward pass for one (unpadded, unbatched) sequence
// of token IDs and returns the L2-normalized [CLS] sentence embedding as
// float32, matching the Embedder interface.
func (m *bertModel) embed(inputIDs []int64) []float32 {
	seqLen := len(inputIDs)
	x := mat.NewDense(seqLen, bertHiddenSize, nil)
	for i, id := range inputIDs {
		for d := 0; d < bertHiddenSize; d++ {
			v := m.wordEmb.At(int(id), d) + m.posEmb.At(i, d) + m.typeEmb.At(0, d)
			x.Set(i, d, v)
		}
	}
	bertLayerNormInPlace(x, m.embLNWeight, m.embLNBias)

	for l := 0; l < bertNumLayers; l++ {
		x = bertAttentionBlock(x, &m.layers[l])
		x = bertFFNBlock(x, &m.layers[l])
	}

	cls := make([]float64, bertHiddenSize)
	for d := 0; d < bertHiddenSize; d++ {
		cls[d] = x.At(0, d)
	}
	bertNormalize(cls)

	out := make([]float32, bertHiddenSize)
	for i, v := range cls {
		out[i] = float32(v)
	}
	return out
}

func bertAttentionBlock(x *mat.Dense, lw *bertLayerWeights) *mat.Dense {
	seqLen, _ := x.Dims()
	q := bertLinear(x, lw.qW, lw.qB)
	k := bertLinear(x, lw.kW, lw.kB)
	v := bertLinear(x, lw.vW, lw.vB)

	context := mat.NewDense(seqLen, bertHiddenSize, nil)
	scale := 1.0 / math.Sqrt(float64(bertHeadDim))
	for h := 0; h < bertNumHeads; h++ {
		qh := bertSliceCols(q, h*bertHeadDim, bertHeadDim)
		kh := bertSliceCols(k, h*bertHeadDim, bertHeadDim)
		vh := bertSliceCols(v, h*bertHeadDim, bertHeadDim)

		var scores mat.Dense
		scores.Mul(qh, kh.T())
		scores.Scale(scale, &scores)
		bertSoftmaxRows(&scores)

		var ctxH mat.Dense
		ctxH.Mul(&scores, vh)
		bertSetCols(context, h*bertHeadDim, &ctxH)
	}

	attnOut := bertLinear(context, lw.attnOutW, lw.attnOutB)
	bertAddInPlace(attnOut, x)
	bertLayerNormInPlace(attnOut, lw.attnLNWeight, lw.attnLNBias)
	return attnOut
}

func bertFFNBlock(x *mat.Dense, lw *bertLayerWeights) *mat.Dense {
	inter := bertLinear(x, lw.interW, lw.interB)
	bertGeluInPlace(inter)
	out := bertLinear(inter, lw.outW, lw.outB)
	bertAddInPlace(out, x)
	bertLayerNormInPlace(out, lw.outLNWeight, lw.outLNBias)
	return out
}

// bertLinear computes x @ w^T + b, where w follows the PyTorch Linear
// convention of shape [out_features, in_features].
func bertLinear(x *mat.Dense, w *mat.Dense, b []float64) *mat.Dense {
	seqLen, _ := x.Dims()
	outDim, _ := w.Dims()
	y := mat.NewDense(seqLen, outDim, nil)
	y.Mul(x, w.T())
	for i := 0; i < seqLen; i++ {
		for j := 0; j < outDim; j++ {
			y.Set(i, j, y.At(i, j)+b[j])
		}
	}
	return y
}

func bertLayerNormInPlace(x *mat.Dense, weight, bias []float64) {
	rows, cols := x.Dims()
	for i := 0; i < rows; i++ {
		var mean float64
		for j := 0; j < cols; j++ {
			mean += x.At(i, j)
		}
		mean /= float64(cols)
		var variance float64
		for j := 0; j < cols; j++ {
			d := x.At(i, j) - mean
			variance += d * d
		}
		variance /= float64(cols)
		denom := math.Sqrt(variance + bertLayerNormEps)
		for j := 0; j < cols; j++ {
			norm := (x.At(i, j) - mean) / denom
			x.Set(i, j, norm*weight[j]+bias[j])
		}
	}
}

func bertSoftmaxRows(x *mat.Dense) {
	rows, cols := x.Dims()
	row := make([]float64, cols)
	for i := 0; i < rows; i++ {
		maxV := math.Inf(-1)
		for j := 0; j < cols; j++ {
			if v := x.At(i, j); v > maxV {
				maxV = v
			}
		}
		var sum float64
		for j := 0; j < cols; j++ {
			e := math.Exp(x.At(i, j) - maxV)
			row[j] = e
			sum += e
		}
		for j := 0; j < cols; j++ {
			x.Set(i, j, row[j]/sum)
		}
	}
}

func bertGeluInPlace(x *mat.Dense) {
	rows, cols := x.Dims()
	for i := 0; i < rows; i++ {
		for j := 0; j < cols; j++ {
			v := x.At(i, j)
			x.Set(i, j, 0.5*v*(1+math.Erf(v/math.Sqrt2)))
		}
	}
}

func bertAddInPlace(dst, other *mat.Dense) {
	rows, cols := dst.Dims()
	for i := 0; i < rows; i++ {
		for j := 0; j < cols; j++ {
			dst.Set(i, j, dst.At(i, j)+other.At(i, j))
		}
	}
}

func bertSliceCols(x *mat.Dense, colStart, ncols int) *mat.Dense {
	rows, _ := x.Dims()
	out := mat.NewDense(rows, ncols, nil)
	for i := 0; i < rows; i++ {
		for j := 0; j < ncols; j++ {
			out.Set(i, j, x.At(i, colStart+j))
		}
	}
	return out
}

func bertSetCols(dst *mat.Dense, colStart int, src *mat.Dense) {
	rows, ncols := src.Dims()
	for i := 0; i < rows; i++ {
		for j := 0; j < ncols; j++ {
			dst.Set(i, colStart+j, src.At(i, j))
		}
	}
}

func bertNormalize(v []float64) {
	var sumSq float64
	for _, x := range v {
		sumSq += x * x
	}
	norm := math.Sqrt(sumSq)
	if norm == 0 {
		return
	}
	for i := range v {
		v[i] /= norm
	}
}
