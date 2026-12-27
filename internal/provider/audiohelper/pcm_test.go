package audiohelper

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"
	"testing"
)

func encodePCM(samples ...int16) []byte {
	var pcm []byte
	for _, sample := range samples {
		pcm = binary.LittleEndian.AppendUint16(pcm, uint16(sample))
	}
	return pcm
}

func decodePCM(t *testing.T, pcm []byte) []int16 {
	t.Helper()
	if len(pcm)%2 != 0 {
		t.Fatalf("%d bytes are not whole samples", len(pcm))
	}
	var samples []int16
	for i := 0; i < len(pcm); i += 2 {
		samples = append(samples, int16(binary.LittleEndian.Uint16(pcm[i:])))
	}
	return samples
}

func sine(samples, rateHz int) []int16 {
	wave := make([]int16, samples)
	for i := range wave {
		wave[i] = int16(20000 * math.Sin(2*math.Pi*440*float64(i)/float64(rateHz)))
	}
	return wave
}

// Chunk borders fall anywhere, even inside a sample.
func TestResamplerIgnoresChunkBorders(t *testing.T) {
	for _, rates := range [][2]int{{16000, 24000}, {24000, 16000}, {16000, 16000}, {22050, 16000}} {
		pcm := encodePCM(sine(500, rates[0])...)
		whole := NewResampler(rates[0], rates[1]).Resample(pcm)
		if got, want := len(whole)/2, 500*rates[1]/rates[0]; got != want {
			t.Fatalf("%v: %d samples, want %d", rates, got, want)
		}
		for _, size := range []int{1, 2, 3, 7, 64, 333} {
			resampler := NewResampler(rates[0], rates[1])
			var chunked []byte
			for chunk := range slices.Chunk(pcm, size) {
				chunked = append(chunked, resampler.Resample(chunk)...)
			}
			if !bytes.Equal(chunked, whole) {
				t.Fatalf("%v: chunks of %d bytes change the audio", rates, size)
			}
		}
	}
}

func TestResamplerKeepsTheWaveform(t *testing.T) {
	const seconds = 1
	down := NewResampler(24000, 16000)
	up := NewResampler(16000, 24000)
	original := sine(24000*seconds, 24000)
	restored := decodePCM(t, up.Resample(down.Resample(encodePCM(original...))))
	if len(restored) != len(original) {
		t.Fatalf("%d samples, want %d", len(restored), len(original))
	}
	// Both conversions together shift the signal by less than one sample.
	for i := 1; i < len(restored); i++ {
		low := min(original[i-1], original[i])
		high := max(original[i-1], original[i])
		if restored[i] < low-300 || restored[i] > high+300 {
			t.Fatalf("sample %d = %d, want about %d", i, restored[i], original[i])
		}
	}
}

func TestResamplerInterpolates(t *testing.T) {
	up := NewResampler(16000, 24000)
	if got, want := decodePCM(t, up.Resample(encodePCM(0, 300, 600))), []int16{0, 100, 300, 500}; !slices.Equal(got, want) {
		t.Fatalf("samples = %v, want %v", got, want)
	}
	down := NewResampler(24000, 16000)
	if got, want := decodePCM(t, down.Resample(encodePCM(0, 300, 600, 900, 1200, 1500))), []int16{150, 600, 1050, 1500}; !slices.Equal(got, want) {
		t.Fatalf("samples = %v, want %v", got, want)
	}
}

func TestResamplerStaysInRange(t *testing.T) {
	var extremes []int16
	for range 100 {
		extremes = append(extremes, math.MaxInt16, math.MinInt16)
	}
	for _, rates := range [][2]int{{16000, 24000}, {24000, 16000}, {48000, 16000}, {8000, 16000}} {
		resampled := decodePCM(t, NewResampler(rates[0], rates[1]).Resample(encodePCM(extremes...)))
		for i := 1; i < len(resampled); i++ {
			if resampled[i] == 0 && resampled[i-1] == 0 {
				t.Fatalf("%v: samples %d and %d overflowed to silence", rates, i-1, i)
			}
		}
		loud := decodePCM(t, NewResampler(rates[0], rates[1]).Resample(encodePCM(slices.Repeat([]int16{math.MinInt16}, 60)...)))
		if slices.Max(loud) != math.MinInt16 {
			t.Fatalf("%v: a constant signal changed: %v", rates, loud)
		}
	}
}

func TestResamplerWithoutWholeSamples(t *testing.T) {
	resampler := NewResampler(16000, 16000)
	if got := resampler.Resample(nil); len(got) != 0 {
		t.Fatalf("nothing became %v", got)
	}
	if got := resampler.Resample([]byte{0x34}); len(got) != 0 {
		t.Fatalf("half a sample became %v", got)
	}
	if got := decodePCM(t, resampler.Resample([]byte{0x12})); !slices.Equal(got, []int16{0x1234}) {
		t.Fatalf("samples = %v", got)
	}
}

func TestPCMSeconds(t *testing.T) {
	for _, test := range []struct {
		bytes, rate int
		want        float64
	}{{0, 16000, 0}, {1, 16000, 0}, {32000, 16000, 1}, {48000, 24000, 1}, {24000, 24000, 0.5}} {
		if got := PCMSeconds(make([]byte, test.bytes), test.rate); got != test.want {
			t.Fatalf("PCMSeconds(%d bytes, %d) = %v, want %v", test.bytes, test.rate, got, test.want)
		}
	}
}

func TestWAVFile(t *testing.T) {
	pcm := encodePCM(1, -2, 3)
	file, err := wavFile(pcm)
	if err != nil {
		t.Fatal(err)
	}
	var header struct {
		RIFF                    [4]byte
		Size                    uint32
		WAVEfmt                 [8]byte
		FormatSize              uint32
		Format, Channels        uint16
		SampleRate, BytesPerSec uint32
		BlockAlign, Bits        uint16
		Data                    [4]byte
		DataSize                uint32
	}
	if err := binary.Read(bytes.NewReader(file), binary.LittleEndian, &header); err != nil {
		t.Fatal(err)
	}
	if string(header.RIFF[:]) != "RIFF" || string(header.WAVEfmt[:]) != "WAVEfmt " || string(header.Data[:]) != "data" {
		t.Fatalf("header = %+v", header)
	}
	if int(header.Size) != len(file)-8 || header.FormatSize != 16 || header.Format != 1 || header.Channels != 1 ||
		header.SampleRate != 16000 || header.BytesPerSec != 32000 || header.BlockAlign != 2 || header.Bits != 16 || header.DataSize != 6 {
		t.Fatalf("header = %+v", header)
	}
	if !bytes.Equal(file[wavHeaderBytes:], pcm) {
		t.Fatalf("audio = %v, want %v", file[wavHeaderBytes:], pcm)
	}
}
