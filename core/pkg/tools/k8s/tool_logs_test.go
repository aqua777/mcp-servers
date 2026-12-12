package k8s

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/yaml"
)

type logsSuite struct{ suite.Suite }

func TestLogsSuite(t *testing.T) { suite.Run(t, new(logsSuite)) }

func (s *logsSuite) logs(core *logsCore, in LogsInput) (string, []string, error) {
	c := newFakeCluster(newFakeDiscovery(nil))
	c.core = core
	res, _, err := (&server{cluster: c}).handleLogs(context.Background(), nil, in)
	if err != nil {
		return "", nil, err
	}
	var rest []string
	for i := 1; i < len(res.Content); i++ {
		rest = append(rest, resultText(s.T(), res, i))
	}
	return resultText(s.T(), res, 0), rest, nil
}

func (s *logsSuite) core(containers []string, body string, inits ...string) *logsCore {
	return newLogsCore(textSource(body), newPod("prod", "web-1", containers, inits...))
}

func (s *logsSuite) input() LogsInput {
	return LogsInput{Verbosity: "minimal", Namespace: "prod", Pod: "web-1"}
}

func (s *logsSuite) TestSingleContainerWithoutContainer() {
	out, extra, err := s.logs(s.core([]string{"app"}, "a\nb\n"), s.input())
	s.Require().NoError(err)
	s.Equal("a\nb\n", out)
	s.Empty(extra)
}

func (s *logsSuite) TestContainerSelection() {
	core := s.core([]string{"app", "sidecar"}, "x", "init")
	in := s.input()
	_, _, err := s.logs(core, in)
	s.ErrorIs(err, ErrInvalidArgument)
	s.Contains(err.Error(), "[app sidecar init]")

	in.Container = "nope"
	_, _, err = s.logs(core, in)
	s.ErrorIs(err, ErrInvalidArgument)
	s.Contains(err.Error(), "[app sidecar init]")

	in.Container = "init"
	_, _, err = s.logs(core, in)
	s.NoError(err)
}

func (s *logsSuite) TestInitContainerCountsTowardsAmbiguity() {
	_, _, err := s.logs(s.core([]string{"app"}, "x", "init"), s.input())
	s.ErrorIs(err, ErrInvalidArgument)
}

func (s *logsSuite) TestOptionsForwarded() {
	core := s.core([]string{"app"}, "x")
	in := s.input()
	in.Previous, in.TailLines, in.SinceSeconds, in.Timestamps = true, 5, 60, true
	_, _, err := s.logs(core, in)
	s.Require().NoError(err)
	s.Require().Len(core.calls, 1)
	opts := core.calls[0]
	s.Equal("app", opts.Container)
	s.True(opts.Previous)
	s.True(opts.Timestamps)
	s.Equal(int64(5), *opts.TailLines)
	s.Equal(int64(60), *opts.SinceSeconds)
	s.Equal(int64(MaxLogBytes+1), *opts.LimitBytes)

	_, _, err = s.logs(core, s.input())
	s.Require().NoError(err)
	s.Nil(core.calls[1].TailLines)
	s.Nil(core.calls[1].SinceSeconds)
}

func (s *logsSuite) TestInvalidInput() {
	core := s.core([]string{"app"}, "x")
	for name, mutate := range map[string]func(*LogsInput){
		"namespace": func(in *LogsInput) { in.Namespace = "" },
		"pod":       func(in *LogsInput) { in.Pod = "" },
		"tail":      func(in *LogsInput) { in.TailLines = -1 },
		"since":     func(in *LogsInput) { in.SinceSeconds = -1 },
	} {
		in := s.input()
		mutate(&in)
		_, _, err := s.logs(core, in)
		s.ErrorIs(err, ErrInvalidArgument, name)
	}
	in := s.input()
	in.Verbosity = "loud"
	_, _, err := s.logs(core, in)
	s.ErrorIs(err, ErrInvalidVerbosity)
}

func (s *logsSuite) TestExactLimitHasNoWarning() {
	body := strings.Repeat("a", MaxLogBytes-1) + "\n"
	out, extra, err := s.logs(s.core([]string{"app"}, body), s.input())
	s.Require().NoError(err)
	s.Len(out, MaxLogBytes)
	s.Empty(extra)
}

func (s *logsSuite) TestOverLimitCutsToLastLine() {
	body := "first\n" + strings.Repeat("a", MaxLogBytes) + "\n"
	out, extra, err := s.logs(s.core([]string{"app"}, body), s.input())
	s.Require().NoError(err)
	s.Equal("first\n", out)
	s.Equal([]string{"# warning: output truncated at 1048576 bytes; use tailLines or sinceSeconds"}, extra)
}

func (s *logsSuite) TestLongSingleLineHardCut() {
	out, extra, err := s.logs(s.core([]string{"app"}, strings.Repeat("a", MaxLogBytes+10)), s.input())
	s.Require().NoError(err)
	s.Len(out, MaxLogBytes)
	s.Len(extra, 1)
}

func (s *logsSuite) TestTruncateLog() {
	cut, truncated := truncateLog([]byte("ab\ncd\nef"), 4)
	s.Equal("ab\n", string(cut))
	s.True(truncated)
	cut, truncated = truncateLog([]byte("ab\ncd\nef"), 8)
	s.Equal("ab\ncd\nef", string(cut))
	s.False(truncated)
	cut, truncated = truncateLog([]byte("ab\ncd\n"), 5)
	s.Equal("ab\ncd", string(cut))
	s.True(truncated)
}

func (s *logsSuite) TestMetadataBlocks() {
	in := s.input()
	in.Verbosity = "standard"
	out, extra, err := s.logs(s.core([]string{"app"}, "line2\nline3\n"), in)
	s.Require().NoError(err)
	s.Equal("line2\nline3\n", out)
	s.Require().Len(extra, 1)
	var meta map[string]any
	s.Require().NoError(yaml.Unmarshal([]byte(extra[0]), &meta))
	s.Equal(map[string]any{"namespace": "prod", "pod": "web-1", "container": "app", "bytes": float64(12), "truncated": false}, meta)

	in.Verbosity, in.TailLines = "full", 2
	_, extra, err = s.logs(s.core([]string{"app"}, "x"), in)
	s.Require().NoError(err)
	s.NoError(yaml.Unmarshal([]byte(extra[0]), &meta))
	s.Equal(float64(2), meta["tailLines"])
	s.Contains(meta, "previous")
	s.Contains(meta, "sinceSeconds")
	s.Contains(meta, "timestamps")
}

func (s *logsSuite) TestMetadataPrecedesTruncationWarning() {
	in := s.input()
	in.Verbosity = "standard"
	_, extra, err := s.logs(s.core([]string{"app"}, strings.Repeat("a", MaxLogBytes+1)), in)
	s.Require().NoError(err)
	s.Require().Len(extra, 2)
	s.Contains(extra[0], "truncated: true")
	s.Contains(extra[1], "# warning: output truncated")
}

const (
	emptyTail    = "; it may log to a file or another destination, or may not have logged yet"
	emptyBase    = `no log output: container "app" of pod "web-1" wrote nothing to stdout or stderr`
	emptyRestart = "; for a restarted container try previous=true"
)

func (s *logsSuite) TestEmptyLog() {
	out, extra, err := s.logs(emptyLogsCore(), LogsInput{Verbosity: "minimal", Namespace: "prod", Pod: "web-1", Container: "app"})
	s.Require().NoError(err)
	s.Equal("", out)
	s.Equal([]string{"# warning: " + emptyBase + emptyTail + emptyRestart}, extra)
}

func (s *logsSuite) TestEmptyLogNote() {
	in := LogsInput{Pod: "web-1", TailLines: 5}
	s.Equal(emptyBase+emptyTail+emptyRestart, emptyLogNote(in, "app"))
	in.SinceSeconds = 60
	s.Equal(emptyBase+" in the last 60 seconds"+emptyTail+"; try a larger sinceSeconds or omit it"+emptyRestart, emptyLogNote(in, "app"))
	in.Previous = true
	s.Equal(emptyBase+" in the last 60 seconds in its previous instance"+emptyTail+"; try a larger sinceSeconds or omit it", emptyLogNote(in, "app"))
	in.SinceSeconds = 0
	s.Equal(emptyBase+" in its previous instance"+emptyTail, emptyLogNote(in, "app"))
	s.NotContains(emptyLogNote(in, "app"), "tail")
}

func (s *logsSuite) TestEmptyLogBlocksPerVerbosity() {
	in := LogsInput{Namespace: "prod", Pod: "web-1", Container: "app", SinceSeconds: 60, TailLines: 3}
	warning := "# warning: " + emptyLogNote(in, "app")

	in.Verbosity = "standard"
	out, extra, err := s.logs(emptyLogsCore(), in)
	s.Require().NoError(err)
	s.Equal("", out)
	s.Require().Len(extra, 2)
	s.Contains(extra[0], "bytes: 0\n")
	s.Contains(extra[0], "truncated: false\n")
	s.NotContains(extra[0], "tailLines")
	s.Equal(warning, extra[1])

	in.Verbosity = "full"
	_, extra, err = s.logs(emptyLogsCore(), in)
	s.Require().NoError(err)
	s.Require().Len(extra, 2)
	for _, key := range []string{"previous: false", "tailLines: 3", "sinceSeconds: 60", "timestamps: false", "bytes: 0"} {
		s.Contains(extra[0], key)
	}
	s.Equal(warning, extra[1])
}

func (s *logsSuite) TestEmptyLogInitContainer() {
	_, extra, err := s.logs(emptyLogsCore(), LogsInput{Verbosity: "minimal", Namespace: "prod", Pod: "web-1", Container: "init"})
	s.Require().NoError(err)
	s.Equal([]string{`# warning: no log output: container "init" of pod "web-1" wrote nothing to stdout or stderr` + emptyTail + emptyRestart}, extra)
}

func (s *logsSuite) TestNonEmptyLogHasNoEmptyWarning() {
	_, extra, err := s.logs(s.core([]string{"app"}, "x\n"), s.input())
	s.Require().NoError(err)
	s.Empty(extra)
}

func (s *logsSuite) TestTruncatedLogHasNoEmptyWarning() {
	_, extra, err := s.logs(s.core([]string{"app"}, strings.Repeat("a", MaxLogBytes+10)), s.input())
	s.Require().NoError(err)
	s.Require().Len(extra, 1)
	s.Contains(extra[0], "output truncated")
	s.NotContains(extra[0], "no log output")
}

func (s *logsSuite) TestPodNotFound() {
	_, _, err := s.logs(newLogsCore(textSource("")), s.input())
	s.True(apierrors.IsNotFound(err))
}

func (s *logsSuite) TestStreamErrors() {
	boom := errors.New("boom")
	pod := newPod("prod", "web-1", []string{"app"})

	_, _, err := s.logs(newLogsCore(func(_ *corev1.PodLogOptions) (io.ReadCloser, error) { return nil, boom }, pod), s.input())
	s.ErrorIs(err, boom)

	mid := func(_ *corev1.PodLogOptions) (io.ReadCloser, error) {
		return io.NopCloser(&failingReader{data: "partial", err: boom}), nil
	}
	_, _, err = s.logs(newLogsCore(mid, pod), s.input())
	s.ErrorIs(err, boom)
	s.Contains(err.Error(), `reading logs of pod "web-1"`)
}

func (s *logsSuite) TestHardCutKeepsUTF8Boundary() {
	// "é" is two bytes; the limit falls between them.
	body := strings.Repeat("a", MaxLogBytes-1) + "é" + "tail"
	out, extra, err := s.logs(s.core([]string{"app"}, body), s.input())
	s.Require().NoError(err)
	s.Equal(strings.Repeat("a", MaxLogBytes-1), out)
	s.True(utf8.ValidString(out))
	s.Len(extra, 1)
}

func (s *logsSuite) TestRuneBoundary() {
	data := []byte("ab\xc3\xa9cd")
	s.Equal(2, runeBoundary(data, 3))
	s.Equal(4, runeBoundary(data, 4))
	s.Equal(0, runeBoundary([]byte("\xa9\xa9"), 1))
}

func (s *logsSuite) TestPropertyCases() { runPropertyCases(s.T(), logsPropertyCases()) }

// logsPropertyCases returns the behavior cases of every logs input property.
func logsPropertyCases() []propertyCase {
	rejectWith := func(want error, property, scenario string, containers []string, mutate func(*LogsInput)) propertyCase {
		return rejectionCaseOf(ToolLogs, property, scenario, func(t *testing.T) {
			s := suiteFor(t, &logsSuite{})
			in := s.input()
			mutate(&in)
			_, _, err := s.logs(s.core(containers, "x"), in)
			s.ErrorIs(err, want)
		})
	}
	reject := func(property, scenario string, containers []string, mutate func(*LogsInput)) propertyCase {
		return rejectWith(ErrInvalidArgument, property, scenario, containers, mutate)
	}
	// opts runs a logs call and returns the PodLogOptions the fake received
	// and the extra content blocks.
	opts := func(s *logsSuite, mutate func(*LogsInput)) (*corev1.PodLogOptions, []string) {
		core := s.core([]string{"app"}, "x\n")
		in := s.input()
		mutate(&in)
		_, extra, err := s.logs(core, in)
		s.Require().NoError(err)
		s.Require().Len(core.calls, 1)
		return core.calls[0], extra
	}
	return []propertyCase{
		effectCaseOf(ToolLogs, "verbosity", "minimal is text only, standard adds metadata, full adds the option keys", func(t *testing.T) {
			s := suiteFor(t, &logsSuite{})
			for verbosity, want := range map[string][]string{"minimal": nil, "standard": {"bytes: 2", "truncated: false"}, "full": {"bytes: 2", "previous: false", "tailLines: 3", "sinceSeconds: 60", "timestamps: false"}} {
				_, extra := opts(s, func(in *LogsInput) { in.Verbosity, in.TailLines, in.SinceSeconds = verbosity, 3, 60 })
				if want == nil {
					s.Empty(extra, verbosity)
					continue
				}
				s.Require().Len(extra, 1, verbosity)
				for _, key := range want {
					s.Contains(extra[0], key, verbosity)
				}
			}
			_, extra := opts(s, func(in *LogsInput) { in.Verbosity = "standard" })
			s.NotContains(extra[0], "tailLines")
		}),
		rejectWith(ErrInvalidVerbosity, "verbosity", "unknown value", []string{"app"}, func(in *LogsInput) { in.Verbosity = "loud" }),
		rejectWith(ErrInvalidVerbosity, "verbosity", "empty value", []string{"app"}, func(in *LogsInput) { in.Verbosity = "" }),
		effectCaseOf(ToolLogs, "namespace", "selects the pod namespace", func(t *testing.T) {
			s := suiteFor(t, &logsSuite{})
			_, _, err := s.logs(s.core([]string{"app"}, "x"), LogsInput{Verbosity: "minimal", Namespace: "dev", Pod: "web-1"})
			s.True(apierrors.IsNotFound(err), "%v", err)
			_, _, err = s.logs(s.core([]string{"app"}, "x"), s.input())
			s.NoError(err)
		}),
		reject("namespace", "empty", []string{"app"}, func(in *LogsInput) { in.Namespace = "" }),
		effectCaseOf(ToolLogs, "pod", "selects the pod", func(t *testing.T) {
			s := suiteFor(t, &logsSuite{})
			in := s.input()
			in.Pod = "web-2"
			_, _, err := s.logs(s.core([]string{"app"}, "x"), in)
			s.True(apierrors.IsNotFound(err), "%v", err)
		}),
		reject("pod", "empty", []string{"app"}, func(in *LogsInput) { in.Pod = "" }),
		effectCaseOf(ToolLogs, "container", "selects the stream, init containers included", func(t *testing.T) {
			s := suiteFor(t, &logsSuite{})
			for _, name := range []string{"sidecar", "init"} {
				core := s.core([]string{"app", "sidecar"}, "x", "init")
				in := s.input()
				in.Container = name
				_, _, err := s.logs(core, in)
				s.Require().NoError(err, name)
				s.Equal(name, core.calls[0].Container)
			}
		}),
		reject("container", "empty on a multi-container pod", []string{"app", "sidecar"}, func(in *LogsInput) {}),
		reject("container", "unknown name", []string{"app", "sidecar"}, func(in *LogsInput) { in.Container = "nope" }),
		effectCaseOf(ToolLogs, "previous", "reaches PodLogOptions and the full metadata", func(t *testing.T) {
			s := suiteFor(t, &logsSuite{})
			got, extra := opts(s, func(in *LogsInput) { in.Verbosity, in.Previous = "full", true })
			s.True(got.Previous)
			s.Contains(extra[0], "previous: true")
		}),
		effectCaseOf(ToolLogs, "tailLines", "reaches PodLogOptions and the full metadata", func(t *testing.T) {
			s := suiteFor(t, &logsSuite{})
			got, extra := opts(s, func(in *LogsInput) { in.Verbosity, in.TailLines = "full", 7 })
			s.Require().NotNil(got.TailLines)
			s.Equal(int64(7), *got.TailLines)
			s.Contains(extra[0], "tailLines: 7")
		}),
		reject("tailLines", "negative", []string{"app"}, func(in *LogsInput) { in.TailLines = -1 }),
		effectCaseOf(ToolLogs, "sinceSeconds", "reaches PodLogOptions and the full metadata", func(t *testing.T) {
			s := suiteFor(t, &logsSuite{})
			got, extra := opts(s, func(in *LogsInput) { in.Verbosity, in.SinceSeconds = "full", 90 })
			s.Require().NotNil(got.SinceSeconds)
			s.Equal(int64(90), *got.SinceSeconds)
			s.Contains(extra[0], "sinceSeconds: 90")
		}),
		reject("sinceSeconds", "negative", []string{"app"}, func(in *LogsInput) { in.SinceSeconds = -1 }),
		effectCaseOf(ToolLogs, "timestamps", "reaches PodLogOptions and the full metadata", func(t *testing.T) {
			s := suiteFor(t, &logsSuite{})
			got, extra := opts(s, func(in *LogsInput) { in.Verbosity, in.Timestamps = "full", true })
			s.True(got.Timestamps)
			s.Contains(extra[0], "timestamps: true")
		}),
	}
}
