package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type ExampleTestSuite struct {
	suite.Suite
}

func TestExampleTestSuite(t *testing.T) {
	suite.Run(t, new(ExampleTestSuite))
}

func (s *ExampleTestSuite) TestMissingKubeconfigGivesClearError() {
	_, err := resolveKubeconfig(filepath.Join(s.T().TempDir(), "absent"))
	s.Require().Error(err)
	s.Contains(err.Error(), "kubeconfig not found")
	s.Contains(err.Error(), "--kubeconfig")
}

func (s *ExampleTestSuite) TestExistingKubeconfigIsReturned() {
	path := filepath.Join(s.T().TempDir(), "config")
	s.Require().NoError(os.WriteFile(path, []byte("x"), 0o600))
	got, err := resolveKubeconfig(path)
	s.Require().NoError(err)
	s.Equal(path, got)
}

func (s *ExampleTestSuite) TestEnvFallback() {
	path := filepath.Join(s.T().TempDir(), "config")
	s.Require().NoError(os.WriteFile(path, []byte("x"), 0o600))
	s.T().Setenv("KUBECONFIG", path+string(os.PathListSeparator)+"/other")
	got, err := resolveKubeconfig("")
	s.Require().NoError(err)
	s.Equal(path, got)
}
