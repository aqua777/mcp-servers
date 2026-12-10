package k8s

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type eventsTestSuite struct {
	suite.Suite
}

func TestEventsTestSuite(t *testing.T) {
	suite.Run(t, new(eventsTestSuite))
}

const eventsPath = "/api/v1/namespaces/default/events"

func (s *eventsTestSuite) TestNoFiltersSortsByLastTimestamp() {
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{
		eventsPath: eventListBody(s.T(),
			eventDoc("Third", "Normal", "m3", "web-1", "2026-01-01T10:09:00Z", ""),
			eventDoc("First", "Normal", "m1", "web-1", "2026-01-01T10:01:00Z", ""),
			eventDoc("Second", "Warning", "m2", "web-1", "2026-01-01T10:05:00Z", "")),
	})
	text := resultText(callTool(s.T(), cs, ToolGetEvents, map[string]any{"group_by": "none"}))
	s.Less(strings.Index(text, "First"), strings.Index(text, "Second"))
	s.Less(strings.Index(text, "Second"), strings.Index(text, "Third"))
	s.Empty(api.queryOf(s.T(), eventsPath).Get("fieldSelector"))
	s.Contains(text, "namespace: default")
}

func (s *eventsTestSuite) TestObjectAndWarningSelectors() {
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{eventsPath: eventListBody(s.T())})
	res := callTool(s.T(), cs, ToolGetEvents, map[string]any{"object_kind": "pods", "object_name": "web-1"})
	s.False(res.IsError, resultText(res))
	s.Contains(resultText(res), "no events found")
	s.Equal("involvedObject.kind=Pod,involvedObject.name=web-1", api.queryOf(s.T(), eventsPath).Get("fieldSelector"))

	callTool(s.T(), cs, ToolGetEvents, map[string]any{"warnings_only": true})
	s.Equal("type=Warning", api.queryOf(s.T(), eventsPath).Get("fieldSelector"))

	callTool(s.T(), cs, ToolGetEvents, map[string]any{"warnings_only": true, "object_kind": "po", "object_name": "web-1"})
	s.Equal("involvedObject.kind=Pod,involvedObject.name=web-1,type=Warning", api.queryOf(s.T(), eventsPath).Get("fieldSelector"))
}

func (s *eventsTestSuite) TestKindAndNameMustBeGivenTogether() {
	cs, api := serveTools(s.T(), Options{}, nil)
	for _, args := range []map[string]any{{"object_kind": "pods"}, {"object_name": "web-1"}} {
		res := callTool(s.T(), cs, ToolGetEvents, args)
		s.True(res.IsError, args)
		s.Contains(resultText(res), "together")
	}
	res := callTool(s.T(), cs, ToolGetEvents, map[string]any{"object_kind": "secrets", "object_name": "tls"})
	s.True(res.IsError)
	s.Empty(api.requests())
}

func (s *eventsTestSuite) TestAllNamespacesAndScope() {
	cs, api := serveTools(s.T(), Options{AllowedNamespaces: []string{"a"}}, nil)
	res := callTool(s.T(), cs, ToolGetEvents, map[string]any{"all_namespaces": true})
	s.True(res.IsError)
	s.Contains(resultText(res), "all_namespaces")
	res = callTool(s.T(), cs, ToolGetEvents, map[string]any{"namespace": "b"})
	s.True(res.IsError)
	s.Empty(api.requests())

	cs, api = serveTools(s.T(), Options{}, map[string]stubResponse{"/api/v1/events": eventListBody(s.T())})
	res = callTool(s.T(), cs, ToolGetEvents, map[string]any{"all_namespaces": true})
	s.False(res.IsError, resultText(res))
	s.Len(api.requestsTo("/api/v1/events"), 1)

	res = callTool(s.T(), cs, ToolGetEvents, map[string]any{"all_namespaces": true, "namespace": "x"})
	s.True(res.IsError)
	s.Contains(resultText(res), "mutually exclusive")
}

func (s *eventsTestSuite) TestEventTimeOnlyEventsSortCorrectly() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		eventsPath: eventListBody(s.T(),
			eventDoc("Later", "Normal", "m", "web-1", "2026-01-01T10:00:00Z", ""),
			eventDoc("Earlier", "Normal", "m", "web-1", "", "2026-01-01T09:00:00.000000Z")),
	})
	text := resultText(callTool(s.T(), cs, ToolGetEvents, map[string]any{"group_by": "none"}))
	s.Less(strings.Index(text, "Earlier"), strings.Index(text, "Later"))
	s.Contains(text, "2026-01-01T09:00:00Z")
}

func (s *eventsTestSuite) TestEventTimeFallbackOrder() {
	at := func(h int) time.Time { return time.Date(2026, 1, 1, h, 0, 0, 0, time.UTC) }
	var e corev1.Event
	e.CreationTimestamp = metav1.NewTime(at(1))
	s.Equal(at(1), eventTime(&e))
	e.FirstTimestamp = metav1.NewTime(at(2))
	s.Equal(at(2), eventTime(&e))
	e.EventTime = metav1.NewMicroTime(at(3))
	s.Equal(at(3), eventTime(&e))
	e.LastTimestamp = metav1.NewTime(at(4))
	s.Equal(at(4), eventTime(&e))

	// Precedence, not recency: a later FirstTimestamp loses to an earlier EventTime.
	var p corev1.Event
	p.FirstTimestamp = metav1.NewTime(at(9))
	p.EventTime = metav1.NewMicroTime(at(5))
	s.Equal(at(5), eventTime(&p))
	p.LastTimestamp = metav1.NewTime(at(2))
	s.Equal(at(2), eventTime(&p))
}

func (s *eventsTestSuite) TestJSONFormatAndCount() {
	doc := eventDoc("BackOff", "Warning", "restarting", "web-1", "2026-01-01T10:05:00Z", "")
	doc["count"] = 7
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{eventsPath: eventListBody(s.T(), doc)})
	res := callTool(s.T(), cs, ToolGetEvents, map[string]any{"format": "json", "group_by": "none"})
	var env struct {
		Data []eventEntry `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &env))
	s.Equal([]eventEntry{{
		Time: "2026-01-01T10:05:00Z", Type: "Warning", Reason: "BackOff", Object: "Pod/web-1", Count: 7, Message: "restarting",
	}}, env.Data)
}

func (s *eventsTestSuite) TestAPIErrorIsReported() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		eventsPath: {Status: 403, Body: statusBody(403, "Forbidden", "no events for you")},
	})
	res := callTool(s.T(), cs, ToolGetEvents, nil)
	s.True(res.IsError)
	s.Contains(resultText(res), "Forbidden")
	s.Contains(resultText(res), "resource=events")
}
