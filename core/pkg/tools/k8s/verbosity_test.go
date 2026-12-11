package k8s

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type verbositySuite struct{ suite.Suite }

func TestVerbositySuite(t *testing.T) { suite.Run(t, new(verbositySuite)) }

func (s *verbositySuite) TestParseValid() {
	for in, want := range map[string]Verbosity{
		"minimal":  VerbosityMinimal,
		"standard": VerbosityStandard,
		"full":     VerbosityFull,
	} {
		got, err := ParseVerbosity(in)
		s.Require().NoError(err, in)
		s.Equal(want, got)
	}
}

func (s *verbositySuite) TestParseInvalid() {
	for _, in := range []string{"", "Minimal", " full", "verbose"} {
		got, err := ParseVerbosity(in)
		s.ErrorIs(err, ErrInvalidVerbosity, in)
		s.Empty(got)
		s.Contains(err.Error(), "minimal, standard, full")
	}
}
