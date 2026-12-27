package uploads

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/tempfile"
)

// limits says how large an upload may be, and up to which size the database takes it.
type limits struct{ total, inline int64 }

// content is an upload before it is stored. What the database takes is in memory. The
// rest is in a temporary file, so that large uploads do not take memory.
type content struct {
	inline []byte
	file   *tempfile.File // or nil
	size   int64
	sha256 string
}

// stage reads an upload to its end. Param is the field of the request that it comes
// from.
func stage(from io.Reader, param string, limits limits) (_ *content, err error) {
	digest := sha256.New()
	from = io.TeeReader(from, digest)
	staged := &content{}
	defer func() {
		if err != nil {
			staged.Close()
		}
	}()
	if staged.inline, err = io.ReadAll(io.LimitReader(from, limits.inline+1)); err != nil {
		return nil, err
	}
	staged.size = int64(len(staged.inline))
	if staged.size > limits.inline && staged.size <= limits.total {
		if staged.file, err = tempfile.New(); err != nil {
			return nil, err
		}
		from = io.MultiReader(bytes.NewReader(staged.inline), from)
		staged.inline = nil
		if staged.size, err = io.Copy(staged.file, io.LimitReader(from, limits.total+1)); err != nil {
			return nil, err
		}
	}
	switch {
	case staged.size == 0:
		return nil, apierror.InvalidRequest("empty_file", param, "File content must not be empty.")
	case staged.size > limits.total:
		return nil, apierror.NewError(http.StatusRequestEntityTooLarge, "invalid_request_error", "file_too_large", param, "File exceeds the configured maximum upload size.")
	}
	staged.sha256 = hex.EncodeToString(digest.Sum(nil))
	return staged, nil
}

// reader returns all of the content, from the start.
func (staged *content) reader() *io.SectionReader {
	if staged.file != nil {
		return io.NewSectionReader(staged.file, 0, staged.size)
	}
	return io.NewSectionReader(bytes.NewReader(staged.inline), 0, staged.size)
}

func (staged *content) Close() {
	if staged != nil && staged.file != nil {
		_ = staged.file.Close()
	}
}
