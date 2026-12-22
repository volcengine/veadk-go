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
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// A caller may reattach the same SDK span to an independent context. Share
// the read/lifecycle lock by span ID pair, never the Viking caller policy.
type knowledgeParentKey struct {
	traceID trace.TraceID
	spanID  trace.SpanID
}

func parentKey(sc trace.SpanContext) knowledgeParentKey {
	return knowledgeParentKey{sc.TraceID(), sc.SpanID()}
}

// Only the returned context retains the snapshot beyond finalization.
type knowledgeSpanAccess struct {
	key   knowledgeParentKey
	final atomic.Pointer[parentSnapshot]
}

type knowledgeParent struct {
	key   knowledgeParentKey
	refs  int // protected by knowledgeParents
	mu    sync.Mutex
	final *parentSnapshot
}

type parentSnapshot struct {
	attrs []attribute.KeyValue
}

// Retain a gate only during a read, child start or parent finish. The table
// holds neither SDK spans nor entries for idle or abandoned searches.
var knowledgeParents = struct {
	sync.Mutex
	active map[knowledgeParentKey]*knowledgeParent
}{active: make(map[knowledgeParentKey]*knowledgeParent)}

func retainKnowledgeParent(key knowledgeParentKey) *knowledgeParent {
	knowledgeParents.Lock()
	defer knowledgeParents.Unlock()
	p := knowledgeParents.active[key]
	if p == nil {
		p = &knowledgeParent{key: key}
		knowledgeParents.active[key] = p
	}
	p.refs++
	return p
}

func (p *knowledgeParent) release() {
	knowledgeParents.Lock()
	defer knowledgeParents.Unlock()
	p.refs--
	if p.refs == 0 {
		delete(knowledgeParents.active, p.key)
	}
}

// Freeze the fields used for inheritance before VeADK finishes the span.
// Ordinary SDK parents can End independently of this lock. SDK v1.46+
// protects the slice returned by Attributes with copy-on-write.
func (p *knowledgeParent) snapshot(span sdktrace.ReadWriteSpan, freeze bool) *parentSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.final != nil {
		return p.final
	}
	values := &parentSnapshot{}
	if freeze {
		p.final = values
	}
	// An ended parent still supplies the model provider for tool metrics.
	// Only a retained snapshot may supply caller identity after End.
	recording := span.IsRecording()
	attrs := span.Attributes()
	values.attrs = make([]attribute.KeyValue, 0, min(len(attrs), 13))
	for _, kv := range attrs {
		if kv.Value.Type() == attribute.STRING && (kv.Key == AttrGenAISystem || (recording && isCallerAttribute(kv.Key))) {
			values.attrs = append(values.attrs, kv)
		}
	}
	return values
}

func parentAttributes(ctx context.Context, span sdktrace.ReadWriteSpan) []attribute.KeyValue {
	p := retainKnowledgeParent(parentKey(span.SpanContext()))
	defer p.release()
	// Acquire the gate first so a concurrent finish cannot be missed
	// between checking the context and reading the live span.
	if saved, ok := ctx.Value(p.key).(*knowledgeSpanAccess); ok {
		if final := saved.final.Load(); final != nil {
			return final.attrs
		}
	}
	return p.snapshot(span, false).attrs
}
