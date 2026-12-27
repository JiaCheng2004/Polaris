package audiohelper

import (
	"encoding/binary"
	"math"
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/safeconv"
)

// ClientSampleRateHz is the only rate at which clients send and receive audio.
const ClientSampleRateHz = 16000

const bytesPerSample = 2

// PCMSeconds returns the duration of mono PCM16 audio.
func PCMSeconds(pcm []byte, rateHz int) float64 {
	return float64(len(pcm)/bytesPerSample) / float64(rateHz)
}

// Resampler converts mono PCM16 audio from one sample rate to another by linear
// interpolation. It continues where the previous chunk ended, so a stream sounds
// the same however it is cut.
type Resampler struct {
	from, to int
	started  bool
	previous int
	phase    int    // time since the last output sample, in units of 1/(from*to) seconds
	partial  []byte // first byte of a sample that the last chunk split
}

// NewResampler converts audio of fromHz to toHz. Both must be positive.
func NewResampler(fromHz, toHz int) *Resampler {
	return &Resampler{from: fromHz, to: toHz}
}

// Resample converts the next chunk of the stream. After n input samples the
// stream has n*to/from output samples, rounded down.
func (r *Resampler) Resample(pcm []byte) []byte {
	if len(r.partial) > 0 {
		pcm = append(r.partial, pcm...)
	}
	whole := len(pcm) - len(pcm)%bytesPerSample
	r.partial = slices.Clone(pcm[whole:])

	in := make([]int16, whole/bytesPerSample)
	_, _ = binary.Decode(pcm[:whole], binary.LittleEndian, in) // cannot fail, the sizes agree
	out := make([]int16, 0, len(in)*r.to/r.from+1)
	for _, sample := range in {
		current := int(sample)
		if !r.started {
			r.started, r.previous = true, current
		}
		for r.phase += r.to; r.phase >= r.from; {
			r.phase -= r.from
			back := float64(current-r.previous) * float64(r.phase) / float64(r.to)
			out = append(out, int16(math.Round(float64(current)-back)))
		}
		r.previous = current
	}
	converted, _ := binary.Append(nil, binary.LittleEndian, out)
	return converted
}

const wavHeaderBytes = 44

// wavFile wraps client audio in a WAV container.
func wavFile(pcm []byte) ([]byte, error) {
	size, err := safeconv.Uint32FromInt("audio size", wavHeaderBytes+len(pcm))
	if err != nil {
		return nil, apierror.InvalidRequest("invalid_audio", "audio", "The committed audio is too long.")
	}
	file := make([]byte, 0, wavHeaderBytes+len(pcm))
	file = append(file, "RIFF"...)
	file = binary.LittleEndian.AppendUint32(file, size-8)
	file = append(file, "WAVEfmt "...)
	file = binary.LittleEndian.AppendUint32(file, 16) // length of the format fields
	file = binary.LittleEndian.AppendUint16(file, 1)  // uncompressed PCM
	file = binary.LittleEndian.AppendUint16(file, 1)  // mono
	file = binary.LittleEndian.AppendUint32(file, ClientSampleRateHz)
	file = binary.LittleEndian.AppendUint32(file, ClientSampleRateHz*bytesPerSample)
	file = binary.LittleEndian.AppendUint16(file, bytesPerSample)
	file = binary.LittleEndian.AppendUint16(file, 8*bytesPerSample)
	file = append(file, "data"...)
	file = binary.LittleEndian.AppendUint32(file, size-wavHeaderBytes)
	return append(file, pcm...), nil
}
