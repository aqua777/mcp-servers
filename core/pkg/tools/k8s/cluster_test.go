package k8s

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

type clusterSuite struct{ suite.Suite }

func TestClusterSuite(t *testing.T) { suite.Run(t, new(clusterSuite)) }

const (
	serverDev  = "http://dev.example.invalid:6443"
	serverProd = "http://prod.example.invalid:6443"
)

// isolate removes every ambient kubeconfig source so the lookup chain only
// sees what the test provides.
func (s *clusterSuite) isolate() {
	s.T().Setenv("KUBECONFIG", "")
	home := s.T().TempDir()
	s.T().Setenv("HOME", home)
	orig := clientcmd.RecommendedHomeFile
	clientcmd.RecommendedHomeFile = filepath.Join(home, ".kube", "config")
	s.T().Cleanup(func() { clientcmd.RecommendedHomeFile = orig })
}

func (s *clusterSuite) kubeconfig(current string) string {
	return writeFile(s.T(), "kubeconfig", kubeconfigYAML(serverDev, serverProd, current))
}

func (s *clusterSuite) TestExplicitKubeconfig() {
	s.isolate()
	c, err := NewCluster(Options{Kubeconfig: s.kubeconfig("dev")})
	s.Require().NoError(err)
	s.NotNil(c.Discovery())
	s.NotNil(c.Dynamic())
	s.NotNil(c.CoreV1())
	s.NotNil(c.OpenAPIV3())
	s.NotNil(c.Tables())
}

func (s *clusterSuite) TestMissingFile() {
	s.isolate()
	_, err := NewCluster(Options{Kubeconfig: filepath.Join(s.T().TempDir(), "absent")})
	s.ErrorIs(err, ErrKubeconfig)
}

func (s *clusterSuite) TestEmptyAndGarbageFiles() {
	s.isolate()
	for name, content := range map[string]string{"empty": "", "garbage": "{{{ not: [yaml"} {
		_, err := NewCluster(Options{Kubeconfig: writeFile(s.T(), name, content)})
		s.ErrorIs(err, ErrKubeconfig, name)
	}
}

func (s *clusterSuite) TestKubeconfigEnvListMerged() {
	s.isolate()
	clusters := writeFile(s.T(), "a", `apiVersion: v1
kind: Config
clusters:
- name: c1
  cluster: {server: "`+serverDev+`"}
users:
- name: u1
  user: {token: t}
`)
	contexts := writeFile(s.T(), "b", `apiVersion: v1
kind: Config
current-context: dev
contexts:
- name: dev
  context: {cluster: c1, user: u1}
`)
	s.T().Setenv("KUBECONFIG", clusters+string(os.PathListSeparator)+contexts)

	cfg, err := loadRESTConfig(Options{})
	s.Require().NoError(err)
	s.Equal(serverDev, cfg.Host)
}

func (s *clusterSuite) TestNoKubeconfigAnywhere() {
	s.isolate()
	_, err := NewCluster(Options{})
	s.ErrorIs(err, ErrKubeconfig)
}

func (s *clusterSuite) TestUnknownContext() {
	s.isolate()
	_, err := NewCluster(Options{Kubeconfig: s.kubeconfig("dev"), Context: "nope"})
	s.ErrorIs(err, ErrContextNotFound)
	s.Contains(err.Error(), `context "nope" not found in kubeconfig`)
}

func (s *clusterSuite) TestContextSelectsNonCurrent() {
	s.isolate()
	cfg, err := loadRESTConfig(Options{Kubeconfig: s.kubeconfig("dev"), Context: "prod"})
	s.Require().NoError(err)
	s.Equal(serverProd, cfg.Host)
}

func (s *clusterSuite) TestEmptyContextUsesCurrent() {
	s.isolate()
	cfg, err := loadRESTConfig(Options{Kubeconfig: s.kubeconfig("dev")})
	s.Require().NoError(err)
	s.Equal(serverDev, cfg.Host)
}

func (s *clusterSuite) TestNoCurrentContext() {
	s.isolate()
	_, err := NewCluster(Options{Kubeconfig: s.kubeconfig("")})
	s.ErrorIs(err, ErrKubeconfig)
	s.Contains(err.Error(), "current-context")
}

func (s *clusterSuite) TestContextWithoutUsableCluster() {
	s.isolate()
	path := writeFile(s.T(), "kubeconfig", `apiVersion: v1
kind: Config
current-context: dev
contexts:
- name: dev
  context: {cluster: missing, user: missing}
`)
	_, err := NewCluster(Options{Kubeconfig: path})
	s.ErrorIs(err, ErrKubeconfig)
}

func (s *clusterSuite) TestClientConstructionFailure() {
	// An unparsable CA bundle makes client construction fail. The dynamic and
	// core client error branches in newRESTCluster are not covered: they run
	// the same config validation as the discovery client, which fails first,
	// so no input can reach them.
	_, err := newRESTCluster(&rest.Config{
		Host:            "https://example.invalid",
		TLSClientConfig: rest.TLSClientConfig{CAData: []byte("not a certificate")},
	})
	s.ErrorIs(err, ErrKubeconfig)
}
