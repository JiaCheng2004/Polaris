package contract_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/contracttest"
)

// The example sends what the contract permits, with and without a key, also with the old bash of
// macOS.
func TestCurlExample(t *testing.T) {
	for _, key := range []string{"", "plr_test_key"} {
		var requests []string
		answers := contracttest.Answers(t)
		server := httptest.NewServer(contracttest.Handler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests = append(requests, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
			answers.ServeHTTP(w, r)
		})))
		command := exec.Command("bash", "examples/curl/chat.sh")
		command.Dir = repositoryRoot(t)
		command.Env = append(os.Environ(), "POLARIS_BASE_URL="+server.URL, "POLARIS_API_KEY="+key)
		output, err := command.CombinedOutput()
		server.Close()
		if err != nil {
			t.Fatalf("with the key %q: %v\n%s", key, err, output)
		}
		authorization := ""
		if key != "" {
			authorization = "Bearer " + key
		}
		want := []string{
			"POST /v1/interactions " + authorization, "POST /v1/interactions " + authorization,
			"POST /v1/embeddings " + authorization, "GET /v1/models " + authorization,
		}
		if !slices.Equal(requests, want) {
			t.Errorf("requests = %q, want %q\n%s", requests, want, output)
		}
	}
}

var (
	shellBlock = regexp.MustCompile("(?ms)^```bash\n(.*?)^```")
	quotedText = regexp.MustCompile(`(?s)'[^']*'|"[^"]*"`)
	attachment = regexp.MustCompile(`=@([\w.-]+)`)
)

// The requests that the documents show are those that the contract permits. Blocks with other
// commands than curl are not run.
func TestDocumentedRequests(t *testing.T) {
	root := repositoryRoot(t)
	var pages []string
	for _, pattern := range []string{"*.md", "docs/*.md", "examples/*.md", "sdk/typescript/*.md", "web/console/*.md"} {
		found, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, found...)
	}
	total := 0
	for _, page := range pages {
		for _, block := range shellBlock.FindAllStringSubmatch(read(t, page), -1) {
			requests := callsOfCurl(block[1])
			if requests == 0 {
				continue
			}
			total += requests
			if seen := run(t, block[1]); seen != requests {
				t.Errorf("%s: %d requests arrived, not %d, from:\n%s", strings.TrimPrefix(page, root), seen, requests, block[1])
			}
		}
	}
	if total < 10 {
		t.Errorf("found only %d requests", total)
	}
}

// callsOfCurl returns how many commands a block has, or 0 if it has others than curl.
func callsOfCurl(block string) int {
	calls := 0
	commands := strings.ReplaceAll(quotedText.ReplaceAllString(block, "''"), "\\\n", " ")
	for command := range strings.Lines(commands) {
		switch command = strings.TrimSpace(command); {
		case command == "" || strings.HasPrefix(command, "#"):
		case strings.HasPrefix(command, "curl ") && !strings.ContainsAny(command, ";|&`$("):
			calls++
		default:
			return 0
		}
	}
	return calls
}

// toTheServer replaces the scheme and the host of every address.
const toTheServer = `shopt -s extglob
curl() { command curl --silent --show-error "${@/#http*(s):\/\/+([!\/])/$GATEWAY}"; }
`

// run sends the requests of a block to a server that holds them against the contract.
func run(t *testing.T, block string) int {
	t.Helper()
	requests := 0
	answers := contracttest.Answers(t)
	server := httptest.NewServer(contracttest.Handler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		answers.ServeHTTP(w, r)
	})))
	defer server.Close()

	directory := t.TempDir()
	for _, file := range attachment.FindAllStringSubmatch(block, -1) {
		if err := os.WriteFile(filepath.Join(directory, file[1]), []byte("content"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	block = strings.ReplaceAll(block, "<id>", "c1b2a390-7d4e-4f60-8a1b-2c3d4e5f6071")
	command := exec.Command("bash", "-ec", toTheServer+block)
	command.Dir = directory
	command.Env = append(os.Environ(), "GATEWAY="+server.URL, "URL="+server.URL, "binding=mcp_1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s\n%s", err, output, block)
	}
	return requests
}
