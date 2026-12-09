package k8s

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Coverage exceptions (hard to simulate, documented per AGENTS.md):
//
//  1. buildClientSet error branches: kubernetes.NewForConfig and
//     dynamic.NewForConfig only fail for configs clientcmd never produces
//     (e.g. an invalid rate limiter), so they cannot be reached from a kubeconfig.
//  2. handler branches that handle formatter.ok marshal failures: the context
//     tools only pass JSON-encodable data. The marshal failure itself is tested
//     directly on the formatter.
//  3. The exec-plugin credential flow is covered by a stub script, but plugin
//     stderr routing to the process stderr is verified manually.
//  4. HOME override for ~/.kube/config cannot be exercised because
//     clientcmd.RecommendedHomeFile is computed once at package init; the test
//     asserts the loader targets that constant instead.

// recordedRequest is one request seen by the fake API server.
type recordedRequest struct {
	Method string
	Path   string
	Auth   string
}

// fakeAPI is an httptest API server that records every request.
type fakeAPI struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []recordedRequest
}

// newFakeAPI starts a plain-HTTP fake API server answering GET requests with
// empty lists. Note clientcmd ignores credentials for non-TLS servers.
func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	return startFakeAPI(t, httptest.NewServer)
}

// newFakeTLSAPI is newFakeAPI over TLS; its certificate is f.Certificate().
func newFakeTLSAPI(t *testing.T) *fakeAPI {
	t.Helper()
	return startFakeAPI(t, httptest.NewTLSServer)
}

// startFakeAPI wires the recording handler into the server built by start.
func startFakeAPI(t *testing.T, start func(http.Handler) *httptest.Server) *fakeAPI {
	t.Helper()
	f := &fakeAPI{}
	f.Server = start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, recordedRequest{Method: r.Method, Path: r.URL.Path, Auth: r.Header.Get("Authorization")})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/version" {
			_, _ = w.Write([]byte(`{"major":"1","minor":"30"}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"NamespaceList","apiVersion":"v1","metadata":{},"items":[]}`))
	}))
	t.Cleanup(f.Close)
	return f
}

// requests returns a copy of the recorded requests.
func (f *fakeAPI) requests() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedRequest(nil), f.reqs...)
}

// nonGet counts recorded requests whose method is not GET.
func (f *fakeAPI) nonGet() int {
	n := 0
	for _, r := range f.requests() {
		if r.Method != http.MethodGet {
			n++
		}
	}
	return n
}

// testKubeconfig builds a kubeconfig with one cluster/user pair per context,
// all pointing at server and authenticating with a static token.
func testKubeconfig(server, current string, names ...string) *clientcmdapi.Config {
	cfg := clientcmdapi.NewConfig()
	cfg.CurrentContext = current
	for _, n := range names {
		cfg.Clusters["cl-"+n] = &clientcmdapi.Cluster{Server: server}
		cfg.AuthInfos["user-"+n] = &clientcmdapi.AuthInfo{Token: "tok-" + n}
		cfg.Contexts[n] = &clientcmdapi.Context{Cluster: "cl-" + n, AuthInfo: "user-" + n}
	}
	return cfg
}

// writeKubeconfig writes cfg under a fresh temp dir and returns the path.
func writeKubeconfig(t *testing.T, cfg *clientcmdapi.Config) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, clientcmd.WriteToFile(*cfg, path))
	return path
}

// mustCluster builds a kubeCluster for the options or fails the test.
func mustCluster(t *testing.T, opts Options) *kubeCluster {
	t.Helper()
	norm, err := normalizeOptions(opts)
	require.NoError(t, err)
	c, err := newCluster(norm)
	require.NoError(t, err)
	return c.(*kubeCluster)
}

// readFile returns the file contents or fails the test.
func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}
