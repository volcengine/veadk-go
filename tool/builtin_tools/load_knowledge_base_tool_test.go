// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd. and/or its affiliates.
// SPDX-License-Identifier: Apache-2.0

package builtin_tools

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/volcengine/veadk-go/v2/integrations/ve_tos"
	"github.com/volcengine/veadk-go/v2/integrations/ve_viking/viking_knowledge"
	"github.com/volcengine/veadk-go/v2/knowledgebase"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/local_knowledge_backend"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/viking_knowledge_backend"
	"github.com/volcengine/veadk-go/v2/knowledgebase/ktypes"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/genai"
)

type knowledgeToolInvocation struct{ agent.StrictContextMock }

func (*knowledgeToolInvocation) Artifacts() agent.Artifacts { return nil }

type countedKnowledgeBackend struct {
	*local_knowledge_backend.LocalKnowledgeBackend
	searchCalls int
	lastQuery   string
}

func (b *countedKnowledgeBackend) Search(query string, opts ...map[string]any) ([]ktypes.KnowledgeEntry, error) {
	b.searchCalls++
	b.lastQuery = query
	return b.SearchWithContext(context.Background(), query, opts...)
}

type runnableKnowledgeTool interface {
	Declaration() *genai.FunctionDeclaration
	Run(agent.Context, any) (map[string]any, error)
}

func newKnowledgeToolFixture(t *testing.T) (runnableKnowledgeTool, *countedKnowledgeBackend, agent.Context) {
	t.Helper()
	local, err := local_knowledge_backend.NewLocalKnowledgeBackend(nil)
	require.NoError(t, err)
	require.NoError(t, local.AddFromText([]string{"The knowledge base launch code is KB-4107."}))
	backend := &countedKnowledgeBackend{LocalKnowledgeBackend: local.(*local_knowledge_backend.LocalKnowledgeBackend)}
	kb, err := knowledgebase.NewKnowledgeBase(backend)
	require.NoError(t, err)
	tool, err := LoadKnowledgeBaseTool(kb)
	require.NoError(t, err)
	runnable, ok := tool.(runnableKnowledgeTool)
	require.True(t, ok)
	invocation := &knowledgeToolInvocation{StrictContextMock: agent.NewStrictContextMock(t.Context())}
	ctx := agent.NewToolContext(invocation, "knowledge-test-call", nil, nil)
	return runnable, backend, ctx
}

func TestLoadKnowledgeBaseToolDeclaration(t *testing.T) {
	tool, _, _ := newKnowledgeToolFixture(t)
	decl := tool.Declaration()
	require.NotNil(t, decl)
	assert.Equal(t, knowledgebase.DefaultName, decl.Name)
	data, err := json.Marshal(decl.ParametersJsonSchema)
	require.NoError(t, err)
	var schema map[string]any
	require.NoError(t, json.Unmarshal(data, &schema))
	assert.Equal(t, "object", schema["type"])
	assert.Equal(t, []any{"query"}, schema["required"])
	assert.Equal(t, false, schema["additionalProperties"])
	properties, ok := schema["properties"].(map[string]any)
	require.True(t, ok)
	query, ok := properties["query"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "string", query["type"])
}

func TestLoadKnowledgeBaseToolRunSearchesLocalKnowledge(t *testing.T) {
	tool, backend, ctx := newKnowledgeToolFixture(t)
	result, err := tool.Run(ctx, map[string]any{"query": "launch code"})
	require.NoError(t, err)
	assert.Equal(t, 1, backend.searchCalls)
	assert.Equal(t, "launch code", backend.lastQuery)
	requireKnowledgeHit(t, result, "The knowledge base launch code is KB-4107.")
}

func requireKnowledgeHit(t *testing.T, result map[string]any, content string) {
	t.Helper()
	data, err := json.Marshal(result)
	require.NoError(t, err)
	var decoded KnowledgeBaseResult
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Len(t, decoded.Result, 1)
	assert.Equal(t, content, decoded.Result[0].Content)
}

func TestLoadKnowledgeBaseToolRunRejectsInvalidArguments(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
	}{
		{name: "missing query", args: map[string]any{}},
		{name: "wrong query type", args: map[string]any{"query": 42}},
		{name: "unexpected property", args: map[string]any{"query": "launch code", "extra": true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool, backend, ctx := newKnowledgeToolFixture(t)
			_, err := tool.Run(ctx, tc.args)
			require.Error(t, err)
			assert.Zero(t, backend.searchCalls)
		})
	}
}

func recordKnowledgeToolSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	t.Setenv("OTEL_SDK_DISABLED", "false")
	old := otel.GetTracerProvider()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSpanProcessor(rec))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(old)
		require.NoError(t, tp.Shutdown(context.Background()))
	})
	return rec
}

func TestKnowledgeToolUsesCallingSpan(t *testing.T) {
	rec := recordKnowledgeToolSpans(t)
	kb, err := knowledgebase.NewKnowledgeBase(ktypes.LocalBackend)
	require.NoError(t, err)
	tool, err := LoadKnowledgeBaseTool(kb)
	require.NoError(t, err)
	ctx, parent := otel.Tracer("test").Start(t.Context(), "execute_tool knowledge_base")
	defer parent.End()
	invocation := &knowledgeToolInvocation{StrictContextMock: agent.NewStrictContextMock(ctx)}
	toolCtx := agent.NewToolContext(invocation, "test-call", nil, nil)
	_, err = tool.(runnableKnowledgeTool).Run(toolCtx, map[string]any{"query": "test"})
	require.NoError(t, err)
	require.Len(t, rec.Ended(), 1)
	span := rec.Ended()[0]
	assert.Equal(t, "retrieval", span.Name())
	assert.Equal(t, parent.SpanContext().SpanID(), span.Parent().SpanID())
}

func TestKnowledgeToolVikingResponseSuffix(t *testing.T) {
	for _, tc := range []struct {
		name, suffix string
		wantError    bool
	}{
		{"whitespace", " \t\r\n", false},
		{"second root", "\n{}", true},
		{"garbage", " trailing", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := recordKnowledgeToolSpans(t)
			old := http.DefaultClient
			t.Cleanup(func() { http.DefaultClient = old })
			requests := 0
			http.DefaultClient = newMockHTTPClient(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == viking_knowledge.CollectionInfoPath {
					return newJSONResponse(http.StatusOK, `{"code":0}`), nil
				}
				require.Equal(t, viking_knowledge.SearchKnowledgePath, req.URL.Path)
				requests++
				return newJSONResponse(http.StatusOK, `{"code":0,"data":{"result_list":[{"content":"fixture"}]}}`+tc.suffix), nil
			})
			kb, err := knowledgebase.NewKnowledgeBase(ktypes.VikingBackend, knowledgebase.WithBackendConfig(&viking_knowledge_backend.Config{
				Index: "test_collection", AK: "sample", SK: "sample", Region: "cn-beijing", Project: "default",
				TosConfig: &ve_tos.Config{Endpoint: "https://test.invalid", Bucket: "test-knowledge", Region: "cn-beijing"},
			}))
			require.NoError(t, err)
			tool, err := LoadKnowledgeBaseTool(kb)
			require.NoError(t, err)
			ctx, parent := otel.Tracer("test").Start(t.Context(), "execute_tool knowledge_base")
			defer parent.End()
			invocation := &knowledgeToolInvocation{StrictContextMock: agent.NewStrictContextMock(ctx)}
			toolCtx := agent.NewToolContext(invocation, "test-call", nil, nil)
			result, err := tool.(runnableKnowledgeTool).Run(toolCtx, map[string]any{"query": "test"})
			require.Equal(t, 1, requests)
			if tc.wantError {
				require.Error(t, err)
				assert.Empty(t, result)
			} else {
				require.NoError(t, err)
				requireKnowledgeHit(t, result, "fixture")
			}
			require.Len(t, rec.Ended(), 2)
			client, retrieval := rec.Ended()[0], rec.Ended()[1]
			assert.Equal(t, "retrieval", retrieval.Name())
			assert.Equal(t, "knowledge_search_knowledge", client.Name())
			assert.True(t, parent.SpanContext().Equal(retrieval.Parent()))
			assert.True(t, retrieval.SpanContext().Equal(client.Parent()))
			assert.Equal(t, tc.wantError, client.Status().Code == codes.Error)
			assert.Equal(t, tc.wantError, retrieval.Status().Code == codes.Error)
		})
	}
}
