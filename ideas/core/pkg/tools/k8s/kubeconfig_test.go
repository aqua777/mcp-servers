package k8s

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

type kubeconfigTestSuite struct {
	suite.Suite
	api *fakeAPI
}

func TestKubeconfigTestSuite(t *testing.T) {
	suite.Run(t, new(kubeconfigTestSuite))
}

func (s *kubeconfigTestSuite) SetupTest() {
	s.api = newFakeAPI(s.T())
	s.T().Setenv("KUBECONFIG", "")
}

func (s *kubeconfigTestSuite) config(current string, names ...string) string {
	return writeKubeconfig(s.T(), testKubeconfig(s.api.URL, current, names...))
}

func (s *kubeconfigTestSuite) TestInitialContextFromCurrentContext() {
	c := mustCluster(s.T(), Options{Kubeconfig: s.config("b", "a", "b")})
	s.Equal("b", c.Current().Name)
	s.True(c.Current().Active)
}

func (s *kubeconfigTestSuite) TestInitialContextFromOptions() {
	c := mustCluster(s.T(), Options{Kubeconfig: s.config("b", "a", "b"), Context: "a"})
	s.Equal("a", c.Current().Name)
}

func (s *kubeconfigTestSuite) TestInitialContextErrors() {
	path := s.config("a", "a", "b")
	cases := map[string]Options{
		"unknown":     {Kubeconfig: path, Context: "zzz"},
		"not allowed": {Kubeconfig: path, Context: "b", AllowedContexts: []string{"a"}},
		"missing":     {Kubeconfig: filepath.Join(s.T().TempDir(), "nope")},
		"no contexts": {Kubeconfig: writeKubeconfig(s.T(), clientcmdapi.NewConfig())},
		"no current":  {Kubeconfig: s.config("", "a")},
		"bad cluster": {Kubeconfig: s.brokenClusterConfig()},
	}
	for name, opts := range cases {
		norm, err := normalizeOptions(opts)
		s.Require().NoError(err, name)
		_, err = newCluster(norm)
		s.Error(err, name)
	}
}

// brokenClusterConfig returns a kubeconfig whose context references a missing cluster.
func (s *kubeconfigTestSuite) brokenClusterConfig() string {
	cfg := testKubeconfig(s.api.URL, "a", "a")
	delete(cfg.Clusters, "cl-a")
	return writeKubeconfig(s.T(), cfg)
}

func (s *kubeconfigTestSuite) TestNamespaceFallsBackToDefault() {
	cfg := testKubeconfig(s.api.URL, "a", "a", "b")
	cfg.Contexts["b"].Namespace = "payments"
	c := mustCluster(s.T(), Options{Kubeconfig: writeKubeconfig(s.T(), cfg)})
	infos, err := c.Contexts()
	s.Require().NoError(err)
	s.Equal("default", infos[0].Namespace)
	s.Equal("payments", infos[1].Namespace)
	s.Equal(s.api.URL, infos[0].Server)
	s.Equal("user-a", infos[0].User)
	s.Equal("cl-a", infos[0].Cluster)
}

func (s *kubeconfigTestSuite) TestExplicitPathOverridesEnv() {
	envPath := writeKubeconfig(s.T(), testKubeconfig(s.api.URL, "env", "env"))
	s.T().Setenv("KUBECONFIG", envPath)
	c := mustCluster(s.T(), Options{Kubeconfig: s.config("opt", "opt")})
	s.Equal("opt", c.Current().Name)
}

func (s *kubeconfigTestSuite) TestKubeconfigEnvMergesFiles() {
	a := writeKubeconfig(s.T(), testKubeconfig(s.api.URL, "a1", "a1"))
	b := writeKubeconfig(s.T(), testKubeconfig(s.api.URL, "", "b1"))
	s.T().Setenv("KUBECONFIG", a+string(os.PathListSeparator)+b)
	c := mustCluster(s.T(), Options{})
	infos, err := c.Contexts()
	s.Require().NoError(err)
	s.Require().Len(infos, 2)
	s.Equal("a1", infos[0].Name)
	s.Equal("b1", infos[1].Name)
}

func (s *kubeconfigTestSuite) TestDefaultLoaderTargetsHomeKubeconfig() {
	rules := newLoadingRules("")
	s.Equal([]string{clientcmd.RecommendedHomeFile}, rules.Precedence)
	s.True(strings.HasSuffix(filepath.ToSlash(clientcmd.RecommendedHomeFile), ".kube/config"))
	s.Empty(rules.ExplicitPath)
}

func (s *kubeconfigTestSuite) TestStandardConfigFieldsHonoured() {
	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsSrv.Close()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})

	cfg := testKubeconfig("https://api.example:6443", "a", "a")
	cfg.Clusters["cl-a"].ProxyURL = "http://127.0.0.1:3128"
	cfg.Clusters["cl-a"].TLSServerName = "sni.example"
	cfg.Clusters["cl-a"].CertificateAuthorityData = caPEM
	cfg.AuthInfos["user-a"].Impersonate = "jane"
	cfg.AuthInfos["user-a"].ImpersonateGroups = []string{"devs"}

	c := mustCluster(s.T(), Options{Kubeconfig: writeKubeconfig(s.T(), cfg), RequestTimeout: 7 * time.Second})
	rc := c.current().restCfg
	s.Equal("https://api.example:6443", rc.Host)
	s.NotNil(rc.Proxy)
	s.Equal("sni.example", rc.TLSClientConfig.ServerName)
	s.Equal(caPEM, rc.TLSClientConfig.CAData)
	s.Equal("tok-a", rc.BearerToken)
	s.Equal("jane", rc.Impersonate.UserName)
	s.Equal([]string{"devs"}, rc.Impersonate.Groups)
	s.Equal(7*time.Second, rc.Timeout)
	s.NotNil(rc.WrapTransport)
}

func (s *kubeconfigTestSuite) TestRestConfigEqualsClientcmdOutputExceptWrapAndTimeout() {
	path := s.config("a", "a")
	c := mustCluster(s.T(), Options{Kubeconfig: path})
	rules := newLoadingRules(path)
	want, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: "a"}).ClientConfig()
	s.Require().NoError(err)
	got := *c.current().restCfg
	s.NotNil(got.WrapTransport)
	s.NotZero(got.Timeout)
	got.WrapTransport, got.Timeout = nil, 0
	want.WrapTransport, want.Timeout = nil, 0
	s.Equal(*want, got)
}

func (s *kubeconfigTestSuite) TestExecPluginTokenReachesServer() {
	script := filepath.Join(s.T().TempDir(), "plugin.sh")
	body := "#!/bin/sh\necho 'plugin note' >&2\n" +
		`echo '{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":{"token":"exec-token"}}'` + "\n"
	s.Require().NoError(os.WriteFile(script, []byte(body), 0o755))

	tlsAPI := newFakeTLSAPI(s.T())
	cfg := testKubeconfig(tlsAPI.URL, "a", "a")
	cfg.Clusters["cl-a"].CertificateAuthorityData = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsAPI.Certificate().Raw})
	cfg.AuthInfos["user-a"] = &clientcmdapi.AuthInfo{Exec: &clientcmdapi.ExecConfig{
		APIVersion:      "client.authentication.k8s.io/v1",
		Command:         script,
		InteractiveMode: clientcmdapi.NeverExecInteractiveMode,
	}}
	c := mustCluster(s.T(), Options{Kubeconfig: writeKubeconfig(s.T(), cfg)})
	_, err := c.current().typed.CoreV1().Namespaces().List(context.Background(), metav1.ListOptions{})
	s.Require().NoError(err)
	reqs := tlsAPI.requests()
	s.Require().NotEmpty(reqs)
	s.Equal("Bearer exec-token", reqs[len(reqs)-1].Auth)
}

func (s *kubeconfigTestSuite) TestUseContextSwitchesAndReflectsInCurrent() {
	c := mustCluster(s.T(), Options{Kubeconfig: s.config("a", "a", "b")})
	ci, err := c.UseContext(context.Background(), "b")
	s.Require().NoError(err)
	s.Equal("b", ci.Name)
	s.Equal("b", c.Current().Name)
}

func (s *kubeconfigTestSuite) TestUseContextErrorsKeepPrevious() {
	c := mustCluster(s.T(), Options{Kubeconfig: s.config("a", "a", "b", "c"), AllowedContexts: []string{"a", "b"}})

	_, err := c.UseContext(context.Background(), "nope")
	s.Require().Error(err)
	s.Contains(err.Error(), "available contexts: a, b, c")
	s.Equal("a", c.Current().Name)

	_, err = c.UseContext(context.Background(), "c")
	s.Require().Error(err)
	s.Contains(err.Error(), "allowed contexts: a, b")
	s.Equal("a", c.Current().Name)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c.UseContext(ctx, "b")
	s.ErrorIs(err, context.Canceled)
	s.Equal("a", c.Current().Name)
}

func (s *kubeconfigTestSuite) TestUseContextPicksUpEditedKubeconfig() {
	path := s.config("a", "a")
	c := mustCluster(s.T(), Options{Kubeconfig: path})
	s.Require().NoError(clientcmd.WriteToFile(*testKubeconfig(s.api.URL, "a", "a", "fresh"), path))
	ci, err := c.UseContext(context.Background(), "fresh")
	s.Require().NoError(err)
	s.Equal("fresh", ci.Name)
}

func (s *kubeconfigTestSuite) TestKubeconfigFileNeverModified() {
	path := s.config("a", "a", "b")
	before := readFile(s.T(), path)
	st1, err := os.Stat(path)
	s.Require().NoError(err)

	c := mustCluster(s.T(), Options{Kubeconfig: path})
	for _, name := range []string{"b", "a", "missing", "b"} {
		_, _ = c.UseContext(context.Background(), name)
	}
	_, err = c.Contexts()
	s.Require().NoError(err)

	st2, err := os.Stat(path)
	s.Require().NoError(err)
	s.Equal(before, readFile(s.T(), path))
	s.True(st1.ModTime().Equal(st2.ModTime()))
}

func (s *kubeconfigTestSuite) TestContextsFlagsAndFreshRead() {
	path := s.config("a", "a", "b", "c")
	c := mustCluster(s.T(), Options{Kubeconfig: path, AllowedContexts: []string{"a", "b"}})
	infos, err := c.Contexts()
	s.Require().NoError(err)
	s.Require().Len(infos, 3)
	s.True(infos[0].Active)
	s.True(infos[0].Allowed)
	s.False(infos[1].Active)
	s.True(infos[1].Allowed)
	s.False(infos[2].Allowed)

	s.Require().NoError(clientcmd.WriteToFile(*testKubeconfig(s.api.URL, "a", "a", "b", "c", "d"), path))
	infos, err = c.Contexts()
	s.Require().NoError(err)
	s.Len(infos, 4)

	s.Require().NoError(os.Remove(path))
	_, err = c.Contexts()
	s.Error(err)
}
