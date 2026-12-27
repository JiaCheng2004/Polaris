package media

import (
	"bytes"
	"fmt"
	"math"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// subRip renders segments as an SRT file.
func subRip(segments []modality.TranscriptSegment) []byte {
	var file bytes.Buffer
	number := 0
	for _, segment := range segments {
		text := strings.ReplaceAll(line(segment.Text), "-->", "->")
		if text == "" {
			continue
		}
		number++
		start, end := span(segment, ',')
		fmt.Fprintf(&file, "%d\n%s --> %s\n%s\n\n", number, start, end, text)
	}
	return file.Bytes()
}

var cueText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// webVTT renders segments as a WebVTT file, in which text can contain markup.
func webVTT(segments []modality.TranscriptSegment) []byte {
	file := bytes.NewBufferString("WEBVTT\n\n")
	for _, segment := range segments {
		text := cueText.Replace(line(segment.Text))
		if text == "" {
			continue
		}
		start, end := span(segment, '.')
		fmt.Fprintf(file, "%s --> %s\n%s\n\n", start, end, text)
	}
	return file.Bytes()
}

// line puts a text on one line, because an empty line would end the caption.
func line(text string) string { return strings.Join(strings.Fields(text), " ") }

func span(segment modality.TranscriptSegment, decimal rune) (start, end string) {
	return timestamp(segment.Start, decimal), timestamp(max(segment.Start, segment.End), decimal)
}

func timestamp(seconds float64, decimal rune) string {
	milliseconds := int64(math.Round(max(seconds, 0) * 1000))
	return fmt.Sprintf("%02d:%02d:%02d%c%03d", milliseconds/3_600_000, milliseconds/60_000%60, milliseconds/1000%60, decimal, milliseconds%1000)
}
