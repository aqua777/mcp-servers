package k8s

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type validationTestSuite struct {
	suite.Suite
}

func TestValidationTestSuite(t *testing.T) {
	suite.Run(t, new(validationTestSuite))
}

func (s *validationTestSuite) TestZeroValueGetsDefaults() {
	got, err := normalizeOptions(Options{})
	s.Require().NoError(err)
	s.Equal(30*time.Second, got.RequestTimeout)
	s.Equal(int64(200), got.DefaultTailLines)
	s.Equal(262144, got.MaxLogBytes)
	s.Equal(262144, got.MaxOutputBytes)
	s.Equal("text", got.OutputFormat)
}

func (s *validationTestSuite) TestExplicitValuesKept() {
	in := Options{OutputFormat: "json", RequestTimeout: time.Second, DefaultTailLines: 5, MaxLogBytes: 6, MaxOutputBytes: 7}
	got, err := normalizeOptions(in)
	s.Require().NoError(err)
	s.Equal(in, got)
}

func (s *validationTestSuite) TestAIModeForcesJSON() {
	got, err := normalizeOptions(Options{AIMode: true})
	s.Require().NoError(err)
	s.Equal("json", got.OutputFormat)
}

func (s *validationTestSuite) TestInvalidOptionsRejected() {
	cases := map[string]Options{
		"format":          {OutputFormat: "yaml"},
		"timeout":         {RequestTimeout: -time.Second},
		"tail":            {DefaultTailLines: -1},
		"log bytes":       {MaxLogBytes: -1},
		"output bytes":    {MaxOutputBytes: -1},
		"dup context":     {AllowedContexts: []string{"a", "a"}},
		"empty context":   {AllowedContexts: []string{""}},
		"dup namespace":   {AllowedNamespaces: []string{"a", "a"}},
		"empty namespace": {AllowedNamespaces: []string{"a", ""}},
	}
	for name, opts := range cases {
		_, err := normalizeOptions(opts)
		s.Error(err, name)
	}
}

func (s *validationTestSuite) TestAllowlistErrorsNameField() {
	_, err := normalizeOptions(Options{AllowedContexts: []string{"x", "x"}})
	s.ErrorContains(err, "AllowedContexts")
	s.ErrorContains(err, `"x"`)
}
