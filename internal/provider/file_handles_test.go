package provider

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// These names are stored in databases. A release that computes other ones can
// neither reuse nor delete the files that an earlier release left with a
// provider.
func TestFileHandleNamesAreStable(t *testing.T) {
	cfg := config.Default()
	cfg.Files.Lifecycle.ActiveKeyID = "second"
	cfg.Files.Lifecycle.Keys = map[string]string{
		"first":  "first-lifecycle-key-material-0000000000000000",
		"second": "second-lifecycle-key-material-000000000000000",
	}
	cfg.Providers = map[string]config.ProviderConfig{
		"openai": {
			DeploymentID: "primary", APIKey: "credential-a", BaseURL: "https://api.openai.com/v1",
			CleanupAuthorities: []config.ProviderCleanupAuthorityConfig{{
				DeploymentID: "retired", APIKey: "credential-b", BaseURL: "https://api.openai.com/v1",
			}},
		},
		"qwen": {
			DeploymentID: "cn", APIKey: "credential-c",
			BaseURL: "https://chat.example.com/v1", FilesBaseURL: "https://files.example.com/v1",
		},
		"bedrock": {AccessKeyID: "AKIA", AccessKeySecret: "secret", SessionToken: "token", Location: "us-east-1"},
	}
	registry, _, err := New(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	for providerName, want := range map[string][]string{
		"openai": {
			"fpc_v1_0Y1d-C7ePJPa4zYu2iJ9IJxPdqSdpQiPX013UMckKZk", // active connection, second key
			"fpc_v1_dzY_LQ4WrySCECFoVMECqcaO9k_9rxeyPt7xiRNfPd0", // active connection, first key
			"fpc_v1_TAlttLRumZQuXcNFoBcWxdQ6JAETMvu73quIkv0Vbpc", // retired connection
			"fpc_v1_UP-1-spaP_mCsVK1naOFHBgbVEcbwFplzZMHnA8XeLU",
		},
		"qwen": {
			"fpc_v1_7l9GiHp4YzhIawxnjUcvyITKd91oZKBbdcM7kNJ9IXk",
			"fpc_v1_KGyEMLOcWdlc7fg_S0I0EzfThOdzV9_WLYRkiESM7QU",
		},
		"bedrock": {
			"fpc_v1_6FysFLttZkNfQQWHhBgBsZHtZIXgUUpUjbuIVDVJ0Nk",
			"fpc_v1_paLd_eqCnWUj4diLsfrZpNDEmm6phJOZIZWw1RdgRkw",
		},
	} {
		if got := cleanupScopes(t, registry, providerName); !slices.Equal(got, want) {
			t.Errorf("%s: FileCleanupScopes() = %q, want %q", providerName, got, want)
		}
	}
	for modelID, want := range map[string][]string{
		"openai/gpt-6.2-sol": {
			"fph_v1_QNaSxRQegYkYfirKxnnjoR9sVzyokZnWj3kt8MXcz90",
			"fph_v1_e_uc-KVBxY_gdfQvBE8wBO0Si0gfI6Ai18lMjH9dSg4",
		},
		"qwen/qwen-long": {
			"fph_v1_xXk70fpy6iquVan3e1bgw_qMZZ6oyfzXv_VLm_Jzdds",
			"fph_v1_JZa6VIdjFAznBI5WmFccYdGR1PddhDopfpcsRgpbllE",
		},
	} {
		providerName, _, _ := strings.Cut(modelID, "/")
		got, err := registry.FileHandleNamespaces(providerName, modelID, "files.materialize", modality.FilePurposeUserData)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: FileHandleNamespaces() = %q, %v, want %q", modelID, got, err, want)
		}
	}
}

func TestFileHandleNamespacesSeparateUses(t *testing.T) {
	registry, _ := newRegistry(t, map[string]config.ProviderConfig{"openai": {APIKey: "a"}}, config.RoutingConfig{})
	seen := map[string]bool{}
	for _, use := range []struct {
		model, operation string
		purpose          modality.FilePurpose
	}{
		{"openai/gpt-6.2-sol", "files.materialize", modality.FilePurposeUserData},
		{"openai/gpt-5.5", "files.materialize", modality.FilePurposeUserData},
		{"openai/gpt-6.2-sol", "images.edit", modality.FilePurposeUserData},
		{"openai/gpt-6.2-sol", "files.materialize", modality.FilePurposeAssistants},
	} {
		namespaces, err := registry.FileHandleNamespaces("openai", use.model, use.operation, use.purpose)
		if err != nil || len(namespaces) != 1 || seen[namespaces[0]] {
			t.Fatalf("FileHandleNamespaces(%+v) = %q, %v, want one name of its own", use, namespaces, err)
		}
		seen[namespaces[0]] = true
	}

	if _, err := registry.FileHandleNamespaces("xai", "xai/grok-4.7", "files.materialize", modality.FilePurposeUserData); !errors.Is(err, ErrAdapterMissing) {
		t.Errorf("unknown provider: error = %v, want ErrAdapterMissing", err)
	}
	for name, use := range map[string][3]string{
		"no model":        {"", "files.materialize", string(modality.FilePurposeUserData)},
		"no operation":    {"openai/gpt-6.2-sol", "", string(modality.FilePurposeUserData)},
		"unknown purpose": {"openai/gpt-6.2-sol", "files.materialize", "mischief"},
	} {
		if _, err := registry.FileHandleNamespaces("openai", use[0], use[1], modality.FilePurpose(use[2])); err == nil {
			t.Errorf("%s: FileHandleNamespaces() succeeded", name)
		}
	}
}

func TestRotationSeparatesFileAccounts(t *testing.T) {
	const base = "https://api.openai.com/v1"
	build := func(settings config.ProviderConfig) *Registry {
		registry, _ := newRegistry(t, map[string]config.ProviderConfig{"openai": settings}, config.RoutingConfig{})
		return registry
	}
	before := build(config.ProviderConfig{DeploymentID: "primary", APIKey: "credential-a", BaseURL: base})
	scopes := cleanupScopes(t, before, "openai")

	rotated := build(config.ProviderConfig{DeploymentID: "primary", APIKey: "credential-b", BaseURL: base})
	if got := cleanupScopes(t, rotated, "openai"); len(got) != 1 || got[0] == scopes[0] {
		t.Fatalf("another credential kept the cleanup scope %q", scopes[0])
	}
	if _, err := rotated.GetFileCleanupAdapter("openai", scopes[0]); !errors.Is(err, ErrAdapterMissing) {
		t.Fatalf("GetFileCleanupAdapter(foreign scope) error = %v, want ErrAdapterMissing", err)
	}

	overlapping := build(config.ProviderConfig{
		DeploymentID: "secondary", APIKey: "credential-b", BaseURL: base,
		CleanupAuthorities: []config.ProviderCleanupAuthorityConfig{{DeploymentID: "primary", APIKey: "credential-a", BaseURL: base}},
	})
	got := cleanupScopes(t, overlapping, "openai")
	if len(got) != 2 || got[1] != scopes[0] {
		t.Fatalf("scopes = %q, want the retired scope %q second", got, scopes[0])
	}
	if former := overlapping.FormerFileScopes(); len(former) != 1 || !slices.Equal(former["openai"], scopes) {
		t.Fatalf("former scopes = %q, want %q", former, scopes)
	}
	if former := before.FormerFileScopes(); len(former) != 0 {
		t.Fatalf("former scopes = %q without a former connection", former)
	}
	active, err := overlapping.GetFilesAdapter("openai")
	if err != nil {
		t.Fatal(err)
	}
	retired, err := overlapping.GetFileCleanupAdapter("openai", scopes[0])
	if err != nil {
		t.Fatal(err)
	}
	if active == retired {
		t.Fatal("files of the retired connection would be deleted with the active credentials")
	}
}

// Files can still be deleted after the active credentials are gone, and startup
// needs the scopes of a disabled provider to recognize what is left with it.
func TestDisabledProviderKeepsItsFileAccounts(t *testing.T) {
	registry, warnings := newRegistry(t, map[string]config.ProviderConfig{"openai": {
		CleanupAuthorities: []config.ProviderCleanupAuthorityConfig{{DeploymentID: "old", APIKey: "old"}},
	}}, config.RoutingConfig{})
	if len(warnings) != 1 {
		t.Fatalf("warnings = %q, want one about missing credentials", warnings)
	}
	scopes := cleanupScopes(t, registry, "openai")
	if len(scopes) != 2 || !slices.Equal(registry.FormerFileScopes()["openai"], scopes[1:]) {
		t.Fatalf("scopes = %q, former ones %q, want one for each connection", scopes, registry.FormerFileScopes())
	}
	if _, err := registry.GetFilesAdapter("openai"); !errors.Is(err, ErrAdapterMissing) {
		t.Errorf("GetFilesAdapter() error = %v, want ErrAdapterMissing", err)
	}
	if _, err := registry.GetFileCleanupAdapter("openai", scopes[0]); !errors.Is(err, ErrAdapterMissing) {
		t.Errorf("GetFileCleanupAdapter(active) error = %v, want ErrAdapterMissing", err)
	}
	if _, err := registry.GetFileCleanupAdapter("openai", scopes[1]); err != nil {
		t.Errorf("GetFileCleanupAdapter(retired) error = %v", err)
	}
}

func TestQwenFilesNeedTheirOwnHost(t *testing.T) {
	build := func(filesBaseURL string) *Registry {
		registry, _ := newRegistry(t, map[string]config.ProviderConfig{"qwen": {
			APIKey: "key", BaseURL: "https://chat.example.com/v1", FilesBaseURL: filesBaseURL,
		}}, config.RoutingConfig{})
		return registry
	}
	without := build("")
	if _, err := without.GetFilesAdapter("qwen"); !errors.Is(err, ErrAdapterMissing) {
		t.Fatalf("GetFilesAdapter() error = %v, want ErrAdapterMissing", err)
	}
	first, second := build("https://files-a.example.com/v1"), build("https://files-b.example.com/v1")
	if _, err := first.GetFilesAdapter("qwen"); err != nil {
		t.Fatalf("GetFilesAdapter() error = %v", err)
	}
	if slices.Equal(cleanupScopes(t, first, "qwen"), cleanupScopes(t, second, "qwen")) {
		t.Error("two file hosts share a cleanup scope")
	}
	// Naming the default host explicitly does not make it another account.
	if !slices.Equal(cleanupScopes(t, without, "qwen"), cleanupScopes(t, build("https://chat.example.com/v1/"), "qwen")) {
		t.Error("the same host has two cleanup scopes")
	}
}

func cleanupScopes(t *testing.T, registry *Registry, providerName string) []string {
	t.Helper()
	scopes, err := registry.FileCleanupScopes(providerName)
	if err != nil {
		t.Fatalf("FileCleanupScopes(%q) error = %v", providerName, err)
	}
	return scopes
}

// Without a key, a handle would have no name that keeps it apart from those of
// other accounts, so files must not be reused at all.
func TestFileHandlesNeedALifecycleKey(t *testing.T) {
	cfg := config.Default()
	cfg.Files.Lifecycle.Keys = nil
	cfg.Providers = map[string]config.ProviderConfig{"openai": {APIKey: "a"}}
	registry, _, err := New(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if namespaces, err := registry.FileHandleNamespaces("openai", "openai/gpt-6.2-sol", "files.materialize", modality.FilePurposeUserData); err == nil {
		t.Errorf("FileHandleNamespaces() = %q, want an error", namespaces)
	}
}
