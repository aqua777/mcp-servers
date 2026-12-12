package k8s

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type apiVersionsSuite struct{ suite.Suite }

func TestAPIVersionsSuite(t *testing.T) { suite.Run(t, new(apiVersionsSuite)) }

func (s *apiVersionsSuite) call(cluster Cluster, verbosity string) (string, error) {
	h := &server{cluster: cluster}
	res, _, err := h.handleAPIVersions(context.Background(), nil, APIVersionsInput{Verbosity: verbosity})
	if err != nil {
		return "", err
	}
	s.Require().Len(res.Content, 1)
	return resultText(s.T(), res, 0), nil
}

func (s *apiVersionsSuite) fixture() Cluster {
	return newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil))
}

func (s *apiVersionsSuite) TestMinimal() {
	out, err := s.call(s.fixture(), "minimal")
	s.Require().NoError(err)
	s.Equal("GROUPVERSION\nv1\napps/v1\nautoscaling/v1\nautoscaling/v2\nbatch/v1\nbatch/v1beta1\nmetrics.k8s.io/v1beta1\n", out)
}

func (s *apiVersionsSuite) TestStandardMarksPreferred() {
	out, err := s.call(s.fixture(), "standard")
	s.Require().NoError(err)
	want := strings.Join([]string{
		"GROUPVERSION\tPREFERRED",
		"v1\ttrue",
		"apps/v1\ttrue",
		"autoscaling/v1\tfalse",
		"autoscaling/v2\ttrue",
		"batch/v1\ttrue",
		"batch/v1beta1\tfalse",
		"metrics.k8s.io/v1beta1\ttrue",
		"",
	}, "\n")
	s.Equal(want, out)
}

func (s *apiVersionsSuite) TestFullColumns() {
	out, err := s.call(s.fixture(), "full")
	s.Require().NoError(err)
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	s.Equal("GROUPVERSION\tGROUP\tVERSION\tPREFERRED", lines[0])
	s.Equal("v1\t\tv1\ttrue", lines[1])
	s.Equal("autoscaling/v1\tautoscaling\tv1\tfalse", lines[3])
}

func (s *apiVersionsSuite) TestInvalidVerbosity() {
	_, err := s.call(s.fixture(), "")
	s.ErrorIs(err, ErrInvalidVerbosity)
}

func (s *apiVersionsSuite) TestDiscoveryErrorWrapped() {
	boom := errors.New("boom")
	_, err := s.call(newFakeCluster(newGroupsDiscovery(nil, boom)), "minimal")
	s.ErrorIs(err, boom)
}

func (s *apiVersionsSuite) TestThroughMCP() {
	srv, err := NewServerWithCluster(s.fixture())
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      ToolAPIVersions,
		Arguments: map[string]any{"verbosity": "minimal"},
	})
	s.Require().NoError(err)
	s.False(res.IsError)
	s.True(strings.HasPrefix(resultText(s.T(), res, 0), "GROUPVERSION\nv1\n"))

	res, err = cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      ToolAPIVersions,
		Arguments: map[string]any{"verbosity": "loud"},
	})
	s.Require().NoError(err)
	s.True(res.IsError)
	s.Contains(resultText(s.T(), res, 0), "minimal, standard, full")
}

func (s *apiVersionsSuite) TestPropertyCases() { runPropertyCases(s.T(), apiVersionsPropertyCases()) }

// apiVersionsPropertyCases returns the behavior cases of the api_versions input property.
func apiVersionsPropertyCases() []propertyCase {
	return []propertyCase{
		effectCaseOf(ToolAPIVersions, "verbosity", "columns per level", func(t *testing.T) {
			s := suiteFor(t, &apiVersionsSuite{})
			header := func(v string) string {
				out, err := s.call(s.fixture(), v)
				s.Require().NoError(err)
				return strings.SplitN(out, "\n", 2)[0]
			}
			s.Equal("GROUPVERSION", header("minimal"))
			s.Equal("GROUPVERSION\tPREFERRED", header("standard"))
			s.Equal("GROUPVERSION\tGROUP\tVERSION\tPREFERRED", header("full"))
		}),
		rejectionCaseOf(ToolAPIVersions, "verbosity", "unknown and empty values", func(t *testing.T) {
			s := suiteFor(t, &apiVersionsSuite{})
			for _, v := range []string{"loud", ""} {
				_, err := s.call(s.fixture(), v)
				s.ErrorIs(err, ErrInvalidVerbosity, v)
			}
		}),
	}
}
