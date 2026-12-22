// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd. and/or its affiliates.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package observability

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/volcengine/veadk-go/v2/knowledgebase/ktypes"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func TestKnowledgeParentLifetime(t *testing.T) {
	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_SPAN_ATTRIBUTE_VALUE_LENGTH_LIMIT", "-1")
	t.Setenv("OTEL_SPAN_ATTRIBUTE_COUNT_LIMIT", "128")
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSpanProcessor(NewVeADKSpanProcessor()))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		require.NoError(t, tp.Shutdown(context.Background()))
	})
	for _, backend := range []string{ktypes.LocalBackend, ktypes.VikingBackend} {
		t.Run(backend, func(t *testing.T) {
			ctx, finish := StartKnowledgeRetrieval(t.Context(), backend, "query", 1)
			parent := trace.SpanFromContext(ctx).(sdktrace.ReadWriteSpan)
			key := parentKey(parent.SpanContext())
			active := func() bool {
				knowledgeParents.Lock()
				defer knowledgeParents.Unlock()
				return knowledgeParents.active[key] != nil
			}
			require.False(t, active())
			parent.SetAttributes(attribute.String(AttrGenAIUserID, "anon"), attribute.String("unrelated", "omit"))
			detached := trace.ContextWithSpan(t.Context(), parent)
			require.Equal(t, "anon", getStringAttribute(parentAttributes(detached, parent), AttrGenAIUserID, ""))
			require.False(t, active())

			// An in-flight child keeps the snapshot until it finishes starting.
			reader := retainKnowledgeParent(key)
			var hits []ktypes.KnowledgeEntry
			var err error
			finish(&hits, &err)
			require.True(t, active())
			require.Equal(t, "anon", getStringAttribute(parentAttributes(detached, parent), AttrGenAIUserID, ""))
			reader.release()
			require.False(t, active())

			attrs := parentAttributes(ctx, parent)
			require.Equal(t, "anon", getStringAttribute(attrs, AttrGenAIUserID, ""))
			require.Empty(t, getStringAttribute(attrs, "unrelated", ""))
			require.Equal(t, []attribute.KeyValue{attribute.String(AttrGenAISystem, FallbackModelProvider)}, parentAttributes(detached, parent))
			require.False(t, active())
		})
	}
}
