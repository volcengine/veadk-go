// Copyright (c) 2026 Beijing Volcano Engine Technology Co., Ltd. and/or its affiliates.
// SPDX-License-Identifier: Apache-2.0

package knowledgebase

import (
	"net/http"
	"runtime"
	"testing"
	"weak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/volcengine/veadk-go/v2/integrations/ve_viking"
	"github.com/volcengine/veadk-go/v2/integrations/ve_viking/viking_knowledge"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/viking_knowledge_backend"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func offlineVikingClient(t *testing.T, body string) *viking_knowledge.Client {
	t.Helper()
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Transport: vikingTransport(func(*http.Request) (*http.Response, error) {
		return reply(http.StatusOK, body)
	})}
	return &viking_knowledge.Client{ClientConfig: &ve_viking.ClientConfig{
		AK: "sample", SK: "sample", Project: "default", Index: "test_collection", Region: "cn-beijing",
	}}
}

func TestVikingScoreFollowsHitAfterReordering(t *testing.T) {
	client := offlineVikingClient(t, `{"code":0,"data":{"result_list":[
		{"point_id":"A"},{"point_id":"B","score":0.25},{"point_id":"C","score":0}]}}`)
	result, err := client.SearchKnowledgeWithContext(t.Context(), "query", 3, false, 0, nil)
	require.NoError(t, err)
	check := func(i int, want float64, present bool) {
		t.Helper()
		score, ok := result.Score(i)
		assert.Equal(t, want, score)
		assert.Equal(t, present, ok)
	}
	hits := result.Data.ResultList
	require.Len(t, hits, 3)
	hits[0], hits[1] = hits[1], hits[0]
	check(0, 0.25, true)
	check(1, 0, false)
	result.Data.ResultList = hits[2:]
	check(0, 0, true)
	check(1, 0, false)
	check(-1, 0, false)
}

const validVikingHit = `{"code":0,"data":{"result_list":[{"content":"fixture"}]}}`

func TestVikingSearchResponseSuffix(t *testing.T) {
	for _, tc := range []struct {
		name, suffix string
		valid        bool
	}{
		{"whitespace", " \t\r\n", true},
		{"garbage", " trailing", false},
		{"second root", "\n{}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := offlineVikingClient(t, validVikingHit+tc.suffix)
			result, err := client.SearchKnowledgeWithContext(t.Context(), "query", 1, false, 0, nil)
			if tc.valid {
				require.NoError(t, err)
				require.Len(t, result.Data.ResultList, 1)
			} else {
				assert.Error(t, err)
				assert.Nil(t, result)
			}
			legacy, err := client.SearchKnowledge("query", 1, false, 0, nil)
			require.NoError(t, err)
			require.Len(t, legacy.Data.ResultList, 1)
			assert.Equal(t, "fixture", legacy.Data.ResultList[0].Content)

			kb := signedSearch(t, func(*http.Request) (*http.Response, error) {
				return reply(http.StatusOK, validVikingHit+tc.suffix)
			})
			hits, err := kb.Search(t.Context(), "query")
			if tc.valid {
				require.NoError(t, err)
				require.Len(t, hits, 1)
				assert.Equal(t, "fixture", hits[0].Content)
			} else {
				assert.ErrorIs(t, err, viking_knowledge_backend.ErrVikingKnowledgeBaseSearch)
				assert.Nil(t, hits)
			}
		})
	}
}

func TestLegacyVikingBackendResponse(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantError  bool
	}{
		{"second root", validVikingHit + "\n{}", false},
		{"garbage", validVikingHit + " trailing", false},
		{"whitespace", validVikingHit + " \t\r\n", false},
		{"invalid first value", `{"code":}` + validVikingHit, true},
		{"missing data", `{"code":0}` + validVikingHit, true},
		{"business error", `{"code":42}` + validVikingHit, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := collectSearch(t, sdktrace.AlwaysSample())
			requests := 0
			kb := signedSearch(t, func(*http.Request) (*http.Response, error) {
				requests++
				return reply(http.StatusOK, tc.body)
			})
			var legacy legacySearcher = kb.Backend
			hits, err := legacy.Search("query")
			require.Equal(t, 1, requests)
			if tc.wantError {
				require.ErrorIs(t, err, viking_knowledge_backend.ErrVikingKnowledgeBaseSearch)
				require.Nil(t, hits)
			} else {
				require.NoError(t, err)
				require.Len(t, hits, 1)
				assert.Equal(t, "fixture", hits[0].Content)
			}

			require.Len(t, s.Ended(), 2)
			client, retrieval := s.Ended()[0], s.Ended()[1]
			assert.False(t, retrieval.Parent().IsValid())
			assert.Equal(t, retrieval.SpanContext().SpanID(), client.Parent().SpanID())
			for _, span := range s.Ended() {
				assert.Equal(t, tc.wantError, span.Status().Code == codes.Error)
			}
			durations := s.durations(t)
			assert.Equal(t, uint64(1), durations[clientDuration].Count)
			assert.Equal(t, uint64(1), durations[retrievalDuration].Count)
		})
	}
}

func TestLegacyVikingSearchKeepsNestedSearchStrict(t *testing.T) {
	// Leave the request context unwrapped by tracing to catch a leaked legacy marker.
	t.Setenv("OTEL_SDK_DISABLED", "true")
	var kb *KnowledgeBase
	calls := 0
	kb = signedSearch(t, func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			hits, err := kb.Search(req.Context(), "inner")
			assert.ErrorIs(t, err, viking_knowledge_backend.ErrVikingKnowledgeBaseSearch)
			assert.Nil(t, hits)
		}
		return reply(http.StatusOK, validVikingHit+"{}")
	})
	var legacy legacySearcher = kb.Backend
	hits, err := legacy.Search("outer")
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Equal(t, "fixture", hits[0].Content)
	assert.Equal(t, 2, calls)
}

func TestVikingMalformedSuccessfulResponses(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"null", "null"},
		{"missing data", `{"code":0}`},
		{"null hit", `{"code":0,"data":{"result_list":[null]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := collectSearch(t, sdktrace.AlwaysSample())
			client := offlineVikingClient(t, tc.body)
			result, err := client.SearchKnowledgeWithContext(t.Context(), "query", 1, false, 0, nil)
			assert.Error(t, err)
			assert.Nil(t, result)
			legacy, err := client.SearchKnowledge("query", 1, false, 0, nil)
			require.NoError(t, err)
			if tc.body == "null" {
				assert.Nil(t, legacy)
			} else {
				assert.NotNil(t, legacy)
			}
			require.Len(t, s.Ended(), 2)
			for _, span := range s.Ended() {
				assert.Contains(t, searchAttrs(span), "error.type")
				assert.NotContains(t, searchAttrs(span), "veadk.knowledge.viking.request")
			}
		})
	}
}

func TestVikingResourceIDOnlyCollection(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	client := offlineVikingClient(t, emptySearch)
	client.Index = ""
	client.ResourceID = "private-resource"
	_, err := client.SearchKnowledgeWithContext(t.Context(), "query", 1, false, 0, nil)
	require.NoError(t, err)
	require.Len(t, s.Ended(), 1)
	attrs := searchAttrs(s.Ended()[0])
	assert.Equal(t, "<unknown_collection>", attrs["gen_ai.knowledge.collection"])
	metric := s.durations(t)[clientDuration]
	collection, ok := metric.Attributes.Value("gen_ai.knowledge.collection")
	require.True(t, ok)
	assert.Equal(t, "<unknown_collection>", collection.AsString())
}

func TestVikingLegacyResponseReleasesRemovedHits(t *testing.T) {
	client := offlineVikingClient(t, `{"code":0,"data":{"result_list":[{"point_id":"A"}]}}`)
	result, err := client.SearchKnowledge("query", 1, false, 0, nil)
	require.NoError(t, err)
	require.Len(t, result.Data.ResultList, 1)
	hit := weak.Make(result.Data.ResultList[0])
	result.Data.ResultList = nil
	runtime.GC()
	assert.Nil(t, hit.Value())
	runtime.KeepAlive(result)
}

func TestVikingPointIDAndMetadata(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	kb := signedSearch(t, func(*http.Request) (*http.Response, error) {
		return reply(200, `{"code":0,"data":{"result_list":[
			{"point_id":"bad\ud800","content":"kept","score":0,"doc_info":{"doc_meta":"[{\"field_name\":\"category\",\"field_value\":\"fruit\"}]"}},
			{"point_id":"bad`+"\xff"+`","content":"also kept"},
			{"point_id":"valid\ufffd","score":0.5,"doc_info":{"doc_meta":"[{\"field_name\":\"score\",\"field_value\":0.7}]"}},
			{"point_id":"valid�","score":0,"doc_info":{"doc_meta":"[{\"id\":\"original\"}]"}},
			{"point_id":"ok\ud83d\ude00"},
			{"point_id":"literal\\ud800"},
			{"point_id":"valid�"}]}}`)
	})
	hits, err := kb.Search(t.Context(), "query")
	require.NoError(t, err)
	require.Len(t, hits, 7)
	assert.Equal(t, "kept", hits[0].Content)
	assert.Equal(t, []map[string]any{
		{"field_name": "category", "field_value": "fruit"},
		{"field_name": "score", "field_value": float64(0)},
	}, hits[0].Metadata)
	assert.Equal(t, "also kept", hits[1].Content)
	assert.Empty(t, hits[1].Metadata)
	assert.Equal(t, []map[string]any{
		{"field_name": "score", "field_value": 0.7},
		{"field_name": "id", "field_value": "valid�"},
	}, hits[2].Metadata)
	assert.Equal(t, []map[string]any{{"id": "original"}, {"score": float64(0)}}, hits[3].Metadata)
	assert.Equal(t, "ok😀", hits[4].Metadata[0]["id"])
	assert.Equal(t, `literal\ud800`, hits[5].Metadata[0]["id"])
	assert.Equal(t, "valid�", hits[6].Metadata[0]["id"])
	require.Len(t, s.Ended(), 2)
	for i, key := range []string{"veadk.knowledge.viking.response", "gen_ai.retrieval.documents"} {
		preview := searchAttrs(s.Ended()[i])[key]
		assert.NotContains(t, preview, "bad")
		assert.Contains(t, preview, "valid�")
	}
}
