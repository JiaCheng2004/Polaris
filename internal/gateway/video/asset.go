package video

import (
	"bufio"
	"errors"
	"io"
	"mime"
	"strconv"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/gin-gonic/gin"
)

func empty() error { return apierror.InvalidResponse("Video provider returned an empty asset.") }

// send streams a video to the caller. Adapters return only what they have found to
// be a video, and the body fails if the video breaks off or is too large. If an error
// comes late, the answer has begun.
func send(c *gin.Context, asset *modality.VideoAsset) error {
	video := bufio.NewReaderSize(asset.Body, 64<<10)
	if _, err := video.Peek(1); errors.Is(err, io.EOF) {
		return empty()
	} else if err != nil {
		return err
	}
	c.Header("Content-Type", contentType(asset.ContentType))
	c.Header("X-Content-Type-Options", "nosniff")
	if asset.ContentLength >= 0 {
		c.Header("Content-Length", strconv.FormatInt(asset.ContentLength, 10))
	}
	sent, err := endpoint.Send(c, video)
	if err == nil && asset.ContentLength >= 0 && sent != asset.ContentLength {
		err = apierror.InvalidResponse("Video provider returned a truncated asset.")
	}
	return err
}

// contentType returns what the caller is told about a video. Some providers name
// types that a browser would treat as something else.
func contentType(declared string) string {
	mediaType, _, err := mime.ParseMediaType(declared)
	if err != nil || !strings.HasPrefix(mediaType, "video/") {
		return "application/octet-stream"
	}
	return mediaType
}
