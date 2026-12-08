// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd. and/or its affiliates.
// SPDX-License-Identifier: Apache-2.0

package builtin_tools

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/volcengine/veadk-go/v2/knowledgebase"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/local_knowledge_backend"
	kbinterface "github.com/volcengine/veadk-go/v2/knowledgebase/interface"
	"github.com/volcengine/veadk-go/v2/knowledgebase/ktypes"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/genai"
)

type knowledgeToolInvocation struct{ agent.StrictContextMock }

func (*knowledgeToolInvocation) Artifacts() agent.Artifacts { return nil }

type countedKnowledgeBackend struct {
	kbinterface.KnowledgeBackend
	searchCalls int
	lastQuery   string
}

func (b *countedKnowledgeBackend) Search(query string, opts ...map[string]any) ([]ktypes.KnowledgeEntry, error) {
	b.searchCalls++
	b.lastQuery = query
	return b.KnowledgeBackend.Search(query, opts...)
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
	backend := &countedKnowledgeBackend{KnowledgeBackend: local}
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
	data, err := json.Marshal(result)
	require.NoError(t, err)
	var decoded KnowledgeBaseResult
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Len(t, decoded.Result, 1)
	assert.Equal(t, "The knowledge base launch code is KB-4107.", decoded.Result[0].Content)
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
