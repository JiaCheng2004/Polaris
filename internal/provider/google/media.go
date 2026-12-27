package google

import (
	"context"
	"mime"
	"net/url"
	"path"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/remotemedia"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

// maxInlineImageBytes keeps a request below the API's limit of 100 MB.
const maxInlineImageBytes int64 = 50 << 20

type inlineData struct {
	MediaType string `json:"mimeType"`
	Data      string `json:"data"`
}

type fileData struct {
	MediaType string `json:"mimeType,omitempty"`
	URI       string `json:"fileUri"`
}

func translateParts(source modality.MessageContent) ([]part, error) {
	if source.Text != nil {
		if *source.Text == "" {
			return nil, nil
		}
		return []part{{Text: *source.Text}}, nil
	}
	parts := make([]part, 0, len(source.Parts))
	for _, piece := range source.Parts {
		var translated part
		var err error
		switch {
		case piece.Type == "text":
			if piece.Text == "" {
				continue
			}
			translated.Text = piece.Text
		case piece.Type == "image_url" && piece.ImageURL != nil:
			translated, err = imagePart(piece.ImageURL.URL, "messages.content.image_url.url")
		case piece.Type == "input_audio" && piece.InputAudio != nil:
			translated, err = audioPart(piece.InputAudio)
		case piece.Attachment() != nil:
			translated, err = filePart(piece.Attachment())
		default:
			err = apierror.InvalidRequest("invalid_content_part", "messages.content.type", "Unsupported content part.")
		}
		if err != nil {
			return nil, err
		}
		parts = append(parts, translated)
	}
	return parts, nil
}

// imagePart accepts a URL, which Google fetches itself, a data URI, or bare
// base64.
func imagePart(reference, field string) (part, error) {
	reference = strings.TrimSpace(reference)
	switch remotemedia.Scheme(reference) {
	case "":
		reference = "data:;base64," + reference
	case "data":
	default:
		return filePart(&modality.FilePart{URL: reference})
	}
	mediaType, encoded, err := remotemedia.LoadImage(context.Background(), nil, reference, field, maxInlineImageBytes)
	if err != nil {
		return part{}, err
	}
	if !strings.HasPrefix(mediaType, "image/") {
		return part{}, apierror.InvalidRequest("unsupported_image_format", field, "The data is not an image in a known format.")
	}
	return part{InlineData: &inlineData{MediaType: mediaType, Data: encoded}}, nil
}

func filePart(file *modality.FilePart) (part, error) {
	if err := chattools.RefuseCitations("Google", file); err != nil {
		return part{}, err
	}
	if location := core.FirstNonEmpty(file.FileID, file.URL); location != "" {
		return part{FileData: &fileData{MediaType: core.FirstNonEmpty(file.MimeType, mediaTypeByName(location)), URI: location}}, nil
	}
	if file.Data == "" {
		return part{}, apierror.InvalidRequest("invalid_file", "messages.content.file", "File content must include file_id, url, or data.")
	}
	mediaType := core.FirstNonEmpty(file.MimeType, mediaTypeByName(file.Filename))
	if mediaType == "" {
		return part{}, apierror.InvalidRequest("missing_mime_type", "messages.content.file.mime_type", "Inline files need a mime_type.")
	}
	return part{InlineData: &inlineData{MediaType: mediaType, Data: file.Data}}, nil
}

// mediaTypeByName guesses the type of a file from the extension of its name or
// URL. It returns nothing for an unknown one; Google then finds out by itself.
func mediaTypeByName(name string) string {
	if location, err := url.Parse(name); err == nil {
		name = location.Path
	}
	mediaType, _, _ := mime.ParseMediaType(mime.TypeByExtension(strings.ToLower(path.Ext(name))))
	return mediaType
}

func audioPart(audio *modality.InputAudioPart) (part, error) {
	mediaType := map[string]string{
		"wav":  "audio/wav",
		"mp3":  "audio/mpeg",
		"ogg":  "audio/ogg",
		"flac": "audio/flac",
		"aac":  "audio/aac",
		"aiff": "audio/aiff",
	}[strings.ToLower(audio.Format)]
	if mediaType == "" {
		return part{}, apierror.InvalidRequest("unsupported_audio_format", "messages.content.input_audio.format", "Google accepts audio as wav, mp3, ogg, flac, aac, or aiff.")
	}
	return part{InlineData: &inlineData{MediaType: mediaType, Data: audio.Data}}, nil
}
