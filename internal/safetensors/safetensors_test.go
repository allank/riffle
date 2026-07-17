package safetensors_test

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"testing"

	"github.com/allank/riffle/internal/safetensors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildFixture constructs a minimal valid safetensors blob in memory,
// holding one F32 tensor.
func buildFixture(t *testing.T, name string, shape []int, values []float32) []byte {
	t.Helper()

	data := make([]byte, len(values)*4)
	for i, v := range values {
		binary.LittleEndian.PutUint32(data[i*4:i*4+4], math.Float32bits(v))
	}

	header := map[string]any{
		name: map[string]any{
			"dtype":        "F32",
			"shape":        shape,
			"data_offsets": []int{0, len(data)},
		},
	}
	headerBytes, err := json.Marshal(header)
	require.NoError(t, err)

	var buf []byte
	lenBuf := make([]byte, 8)
	binary.LittleEndian.PutUint64(lenBuf, uint64(len(headerBytes)))
	buf = append(buf, lenBuf...)
	buf = append(buf, headerBytes...)
	buf = append(buf, data...)
	return buf
}

func TestParseAndF32(t *testing.T) {
	values := []float32{1, 2, 3, 4, 5, 6}
	raw := buildFixture(t, "weight", []int{2, 3}, values)

	f, err := safetensors.Parse(raw)
	require.NoError(t, err)

	shape, err := f.Shape("weight")
	require.NoError(t, err)
	assert.Equal(t, []int{2, 3}, shape)

	got, err := f.F32("weight")
	require.NoError(t, err)
	assert.Equal(t, values, got)
}

func TestF32MissingTensor(t *testing.T) {
	raw := buildFixture(t, "weight", []int{1}, []float32{1})
	f, err := safetensors.Parse(raw)
	require.NoError(t, err)

	_, err = f.F32("does-not-exist")
	assert.Error(t, err)
}

func TestParseTruncated(t *testing.T) {
	_, err := safetensors.Parse([]byte{1, 2, 3})
	assert.Error(t, err)
}
