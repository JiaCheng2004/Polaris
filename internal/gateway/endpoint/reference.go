package endpoint

import (
	"net/url"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

// fileServers hold the files that were uploaded to a provider. It reads them for every
// request of the same account.
var fileServers = []string{"generativelanguage.googleapis.com", "api.replicate.com"}

// CheckReference refuses the addresses of media that a provider reads with the rights of
// the operator, such as s3:// and gs://. All projects share the operator's accounts, so
// a caller could reach what belongs to somebody else. What remains are web addresses and
// the content itself, as a data URI or in base64.
func CheckReference(field, reference string) error {
	reference = strings.TrimSpace(reference)
	scheme, _, found := strings.Cut(reference[:min(len(reference), 64)], ":")
	switch scheme = strings.ToLower(scheme); {
	case !found, scheme == "data":
		return nil
	case scheme == "http", scheme == "https":
		address, err := url.Parse(reference)
		if err == nil && address.Host != "" && !slices.Contains(fileServers, strings.ToLower(strings.TrimSuffix(address.Hostname(), "."))) {
			return nil
		}
	}
	return apierror.InvalidRequest("media_url_not_allowed", field, "Media must be given by a web address or as data. Files that were uploaded to a provider cannot be used; upload them to Polaris instead.")
}
