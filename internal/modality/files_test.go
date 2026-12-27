package modality

import "testing"

func TestFilePurposeStableValues(t *testing.T) {
	for _, purpose := range []FilePurpose{FilePurposeUserData, FilePurposeVision, FilePurposeAssistants} {
		if !purpose.Valid() {
			t.Fatalf("stable purpose %q is invalid", purpose)
		}
	}
	for _, purpose := range []FilePurpose{"", "batch", "file_extract", "fine-tune"} {
		if purpose.Valid() {
			t.Fatalf("excluded purpose %q is valid", purpose)
		}
	}
}
