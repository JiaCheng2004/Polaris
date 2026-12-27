package uploads

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"strconv"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/capability"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

const linkKind = "flt_"

// link is what the token in a download link stands for. It narrows the use of the link
// to a short time and to the credential that got it.
type link struct {
	File       string `json:"f"`
	Project    string `json:"p"`
	Credential string `json:"k"`
}

func signLink(who *caller, file *store.File) (string, error) {
	cfg := who.snapshot.Config
	token, err := capability.Issue(cfg.Security.TokenSigning, linkKind,
		link{File: file.PolarisID, Project: file.ProjectID, Credential: who.credential()},
		time.Now().Add(config.EffectiveFileDownloadTTL(cfg.Files.Downloads.TokenTTL)))
	if err != nil {
		return "", unavailable("token_signing_unavailable", "File download token signing is unavailable.")
	}
	return token, nil
}

// Content handles GET /v1/files/:id/content.
func (h *Handler) Content(c *gin.Context) error {
	who, err := h.identify(c)
	if err != nil {
		return err
	}
	cfg := who.snapshot.Config
	// Without a token, the credential decides, as it does for everything else about a file.
	if token := strings.TrimSpace(c.Query("token")); token != "" {
		granted, _, err := capability.Open[link](cfg.Security.TokenSigning, linkKind, token)
		if errors.Is(err, capability.ErrExpired) {
			return gone("token", "File download token has expired.")
		}
		if err != nil || granted != (link{File: c.Param("id"), Project: who.project, Credential: who.credential()}) {
			return notFound("token")
		}
	}
	file, err := h.find(c, who)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	content, err := files.Open(ctx, h.deps.Store, cfg.Files, file)
	if err != nil {
		return downloadError(endpoint.StoreError(ctx, err))
	}
	defer func() { _ = content.Close() }()
	// A file that fits into the buffer is verified before the answer begins. For others
	// the last part is held back until all of the file is known to be right.
	verified := bufio.NewReaderSize(content, 64<<10)
	if _, err := verified.Peek(verified.Size()); err != nil && !errors.Is(err, io.EOF) {
		return downloadError(endpoint.StoreError(ctx, err))
	}
	describeDownload(c, file)
	h.audit(c, "file.content_download", file, nil)
	_, err = endpoint.Send(c, verified)
	return err
}

// downloadError names the field of this route.
func downloadError(err *apierror.APIError) error {
	if err.Param == "file_id" {
		err.Param = "id"
	}
	return err
}

// describeDownload tells the caller what follows. A browser must only save it, since
// anybody can have uploaded anything.
func describeDownload(c *gin.Context, file *store.File) {
	digest, _ := hex.DecodeString(strings.TrimSpace(file.Sha256))
	c.Header("Content-Type", file.MimeType)
	c.Header("Content-Length", strconv.FormatInt(file.Size, 10))
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": file.OriginalFilename}))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "sandbox; default-src 'none'")
	c.Header("Cache-Control", "private, no-store")
	c.Header("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(digest)+":")
	c.Header("ETag", `"sha256-`+hex.EncodeToString(digest)+`"`)
}
