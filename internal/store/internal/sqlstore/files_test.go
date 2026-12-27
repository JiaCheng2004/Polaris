package sqlstore

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestAdmitCountsTheNewFile(t *testing.T) {
	used := FileUsage{Bytes: 90, Count: 2, StagedBytes: 40}
	staged := store.FileLifecycleStaging
	for name, test := range map[string]struct {
		usage FileUsage
		file  store.File
		want  error
	}{
		"no limits":                              {used, store.File{Size: 10}, nil},
		"last byte":                              {used, store.File{Size: 10, AdmissionLimitBytes: 100}, nil},
		"one byte too many":                      {used, store.File{Size: 11, AdmissionLimitBytes: 100}, store.ErrFileQuotaExceeded},
		"last file":                              {used, store.File{Size: 10, AdmissionLimitCount: 3}, nil},
		"one file too many":                      {used, store.File{Size: 10, AdmissionLimitCount: 2}, store.ErrFileQuotaExceeded},
		"overflow":                               {used, store.File{Size: math.MaxInt64}, store.ErrFileQuotaExceeded},
		"last staged byte":                       {used, store.File{Size: 10, LifecycleState: staged, AdmissionLimitStagedBytes: 50}, nil},
		"too many staged bytes":                  {used, store.File{Size: 11, LifecycleState: staged, AdmissionLimitStagedBytes: 50}, store.ErrFileStagingLimitExceeded},
		"staging limit is only for staged files": {used, store.File{Size: 11, AdmissionLimitStagedBytes: 50}, nil},
		"standard staging limit":                 {FileUsage{StagedBytes: 1}, store.File{Size: store.MaxProjectStagedFileBytes, LifecycleState: staged}, store.ErrFileStagingLimitExceeded},
		"quota has priority":                     {used, store.File{Size: 11, LifecycleState: staged, AdmissionLimitBytes: 100, AdmissionLimitStagedBytes: 50}, store.ErrFileQuotaExceeded},
	} {
		if err := test.usage.Admit(test.file); !errors.Is(err, test.want) || (err == nil) != (test.want == nil) {
			t.Errorf("%s: Admit() error = %v, want %v", name, err, test.want)
		}
	}
	for _, size := range []int64{0, -1} {
		if err := used.Admit(store.File{Size: size}); err == nil {
			t.Errorf("a file with %d bytes was admitted", size)
		}
	}
}

// Without one of these values nobody could delete the file at the provider.
func TestIncompleteProviderRecordsAreRefused(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	claim := store.FileProviderMaterializationClaim{
		ClaimID: "claim", PolarisID: "file", Provider: "provider", Namespace: "namespace", CleanupScope: "scope",
		ModelID: "model", Operation: "operation", Purpose: "user_data", CreatedAt: now, LeaseExpiresAt: now.Add(time.Minute),
	}
	if err := CheckMaterializationClaim(claim, now); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(claim *store.FileProviderMaterializationClaim){
		"claim ID":      func(claim *store.FileProviderMaterializationClaim) { claim.ClaimID = "" },
		"file":          func(claim *store.FileProviderMaterializationClaim) { claim.PolarisID = " " },
		"provider":      func(claim *store.FileProviderMaterializationClaim) { claim.Provider = "" },
		"namespace":     func(claim *store.FileProviderMaterializationClaim) { claim.Namespace = "" },
		"scope":         func(claim *store.FileProviderMaterializationClaim) { claim.CleanupScope = "" },
		"model":         func(claim *store.FileProviderMaterializationClaim) { claim.ModelID = "" },
		"operation":     func(claim *store.FileProviderMaterializationClaim) { claim.Operation = "" },
		"purpose":       func(claim *store.FileProviderMaterializationClaim) { claim.Purpose = "other" },
		"creation time": func(claim *store.FileProviderMaterializationClaim) { claim.CreatedAt = time.Time{} },
		"future lease":  func(claim *store.FileProviderMaterializationClaim) { claim.LeaseExpiresAt = now },
		"lease": func(claim *store.FileProviderMaterializationClaim) {
			claim.CreatedAt = claim.LeaseExpiresAt
		},
	} {
		changed := claim
		change(&changed)
		if CheckMaterializationClaim(changed, now) == nil {
			t.Errorf("a claim without %s was accepted", name)
		}
	}
	handle := store.FileProviderHandle{
		PolarisID: "file", Namespace: "namespace", CleanupScope: "scope", Provider: "provider", ModelID: "model",
		Operation: "operation", ProviderFileID: "provider file", Purpose: "user_data",
	}
	if err := CheckProviderHandle(handle); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(handle *store.FileProviderHandle){
		"file":          func(handle *store.FileProviderHandle) { handle.PolarisID = "" },
		"namespace":     func(handle *store.FileProviderHandle) { handle.Namespace = "" },
		"scope":         func(handle *store.FileProviderHandle) { handle.CleanupScope = "" },
		"provider":      func(handle *store.FileProviderHandle) { handle.Provider = "" },
		"model":         func(handle *store.FileProviderHandle) { handle.ModelID = "" },
		"operation":     func(handle *store.FileProviderHandle) { handle.Operation = "" },
		"provider file": func(handle *store.FileProviderHandle) { handle.ProviderFileID = " " },
		"purpose":       func(handle *store.FileProviderHandle) { handle.Purpose = "" },
	} {
		changed := handle
		change(&changed)
		if CheckProviderHandle(changed) == nil {
			t.Errorf("a handle without %s was accepted", name)
		}
	}
}
