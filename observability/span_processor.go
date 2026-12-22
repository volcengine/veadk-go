package observability

import (
	"context"
	"maps"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/agent"
)

type veadkSpanProcessor struct{}

type semanticSpanKind int

const (
	semanticSpanUnknown semanticSpanKind = iota
	semanticSpanInvocation
	semanticSpanAgent
	semanticSpanLLM
	semanticSpanTool
)

func NewVeADKSpanProcessor() sdktrace.SpanProcessor {
	return &veadkSpanProcessor{}
}

func (p *veadkSpanProcessor) OnStart(ctx context.Context, span sdktrace.ReadWriteSpan) {
	p.setCommonAttributes(ctx, span)
	p.setSemanticAttributes(ctx, span)
}

func (p *veadkSpanProcessor) OnEnd(span sdktrace.ReadOnlySpan) {
	if classifySemanticSpanKind(span.Name()) != semanticSpanTool {
		return
	}

	duration := span.EndTime().Sub(span.StartTime()).Seconds()
	if duration <= 0 {
		return
	}

	toolName := strings.TrimPrefix(span.Name(), SpanPrefixExecuteTool)
	if toolName == "" {
		toolName = "<unknown_tool_name>"
	}

	modelProvider := getStringAttribute(span.Attributes(), AttrGenAISystem, FallbackModelProvider)
	metricAttrs := []attribute.KeyValue{
		attribute.String(MetricAttrGenAIOperationName, toolName),
		attribute.String(MetricAttrGenAIOperationType, OperationTypeTool),
		attribute.String(AttrGenAISystem, modelProvider),
	}

	RecordOperationDuration(context.Background(), duration, metricAttrs...)
	RecordAPMPlusSpanLatency(context.Background(), duration, metricAttrs...)
	p.recordToolTokenUsageFromSpanAttributes(span, metricAttrs)
}

func (p *veadkSpanProcessor) Shutdown(context.Context) error { return nil }

func (p *veadkSpanProcessor) ForceFlush(context.Context) error { return nil }

func (p *veadkSpanProcessor) setCommonAttributes(ctx context.Context, span sdktrace.ReadWriteSpan) {
	provider := FallbackModelProvider
	parent, _ := trace.SpanFromContext(ctx).(sdktrace.ReadWriteSpan)
	knowledgeName := span.Name() == retrievalSpan || span.Name() == vikingSpan
	knowledge := knowledgeName && span.InstrumentationScope().Name == InstrumentationName
	if knowledge && span.Name() == vikingSpan {
		provider = "viking_knowledge"
	} else if value, ok := ctx.Value(ContextKeyModelProvider).(string); ok && value != "" {
		provider = value
	} else if parent != nil {
		provider = getStringAttribute(parentAttributes(ctx, parent), AttrGenAISystem, FallbackModelProvider)
	}

	if knowledgeName && !knowledge {
		// An unrelated instrumenter may use the same span name.
		provider = getStringAttribute(span.Attributes(), AttrGenAISystem, provider)
	}

	var operation string
	if knowledge {
		operation = span.Name()
	}
	caller := resolveSpanCaller(ctx, parent, operation)
	span.SetAttributes(
		attribute.String(AttrCozeloopReportSource, DefaultCozeLoopReportSource),
		attribute.String(AttrGenAISystem, provider),
		attribute.String(AttrGenAISystemVersion, Version),
		attribute.String(AttrInstrumentation, Version),
		attribute.String(AttrCozeloopCallType, GetCallType(ctx)),
		attribute.String(AttrGenAISessionID, caller.sessionID),
		attribute.String(AttrSessionID, caller.sessionID),
		attribute.String(AttrGenAIUserID, caller.userID),
		attribute.String(AttrUserID, caller.userID),
		attribute.String(AttrGenAIAppName, caller.appName),
		attribute.String(AttrAppNameUnderline, caller.appName),
		attribute.String(AttrAppNameDot, caller.appName),
		attribute.String(AttrGenAIInvocationID, caller.invocationID),
		attribute.String(AttrInvocationID, caller.invocationID),
		attribute.String(AttrGenAIAgentName, caller.agentName),
		attribute.String(AttrAgentName, caller.agentName),
		attribute.String(AttrAgentNameDot, caller.agentName),
	)
	if start, ok := ctx.(interface{ retrievalStartState() *retrievalStart }); ok && operation == retrievalSpan {
		// Capture SDK truncation now, before the next synchronous processor
		// can redact the retrieval's attributes.
		state := start.retrievalStartState()
		state.once.Do(func() {
			state.saved = &retrievalCaller{spanCaller: caller, initial: visibleCallerAttributes(span.Attributes())}
		})
	}
}

// Only the retrieval's own Start receives this context directly. The SDK
// wraps it when it attaches the new span to the returned context.
type retrievalStart struct {
	once  sync.Once
	saved *retrievalCaller
}

func (s *retrievalStart) retrievalStartState() *retrievalStart { return s }

func (s *retrievalStart) bind(original, next context.Context, span trace.Span) context.Context {
	// Dropped spans and providers without our processor have no OnStart
	// snapshot. Resolve the original ADK context in that case.
	s.once.Do(func() {
		parent, _ := trace.SpanFromContext(original).(sdktrace.ReadWriteSpan)
		s.saved = &retrievalCaller{spanCaller: resolveSpanCaller(original, parent, retrievalSpan)}
		if recorded, ok := span.(sdktrace.ReadOnlySpan); ok && span.IsRecording() {
			s.saved.initial = visibleCallerAttributes(recorded.Attributes())
		}
	})
	sc := span.SpanContext()
	return context.WithValue(next, retrievalCallerKey{sc.TraceID(), sc.SpanID()}, s.saved)
}

// Preserve ADK interfaces for the sampler and other processors too.
func (s *retrievalStart) wrap(ctx context.Context) context.Context {
	switch c := ctx.(type) {
	case agent.Context:
		return struct {
			agent.Context
			*retrievalStart
		}{c, s}
	case agent.InvocationContext:
		return struct {
			agent.InvocationContext
			*retrievalStart
		}{c, s}
	default:
		return struct {
			context.Context
			*retrievalStart
		}{ctx, s}
	}
}

type spanCaller struct {
	sessionID, userID, appName, invocationID, agentName string
}

type retrievalCallerKey struct {
	traceID trace.TraceID
	spanID  trace.SpanID
}

type retrievalCaller struct {
	spanCaller
	initial map[string]string
}

func retrievalCallerFromContext(ctx context.Context) *retrievalCaller {
	sc := trace.SpanContextFromContext(ctx)
	saved, _ := ctx.Value(retrievalCallerKey{sc.TraceID(), sc.SpanID()}).(*retrievalCaller)
	return saved
}

func isCallerAttribute(key attribute.Key) bool {
	switch key {
	case AttrGenAISessionID, AttrSessionID, AttrGenAIUserID, AttrUserID,
		AttrGenAIAppName, AttrAppNameUnderline, AttrAppNameDot,
		AttrGenAIInvocationID, AttrInvocationID, AttrGenAIAgentName, AttrAgentName, AttrAgentNameDot:
		return true
	}
	return false
}

// Keep only the visible identity strings, including empty values.
func visibleCallerAttributes(attrs []attribute.KeyValue) map[string]string {
	values := make(map[string]string, 12)
	for _, kv := range attrs {
		if kv.Value.Type() == attribute.STRING && isCallerAttribute(kv.Key) {
			values[string(kv.Key)] = kv.Value.AsString()
		}
	}
	return values
}

func (r *retrievalCaller) changedAttributes(attrs []attribute.KeyValue) map[string]string {
	current := visibleCallerAttributes(attrs)
	for key, value := range current {
		if initial, ok := r.initial[key]; ok && initial == value {
			delete(current, key)
		}
	}
	return current
}

func resolveSpanCaller(ctx context.Context, parent sdktrace.ReadWriteSpan, knowledgeOp string) spanCaller {
	sessionID := FallbackSessionID
	userID := FallbackUserID
	appName := FallbackAppName
	invocationID := FallbackInvocationID
	agentName := FallbackAgentName

	if ivc, ok := ctx.(agent.InvocationContext); ok {
		if s := ivc.Session(); s != nil {
			if s.ID() != "" {
				sessionID = s.ID()
			}
			if s.UserID() != "" {
				userID = s.UserID()
			}
			if s.AppName() != "" {
				appName = s.AppName()
			}
		}
		if ivc.InvocationID() != "" {
			invocationID = ivc.InvocationID()
		}
		if ivc.Agent() != nil && ivc.Agent().Name() != "" {
			agentName = ivc.Agent().Name()
		}
	}

	if cctx, ok := ctx.(agent.Context); ok {
		if cctx.SessionID() != "" {
			sessionID = cctx.SessionID()
		}
		if cctx.UserID() != "" {
			userID = cctx.UserID()
		}
		if cctx.AppName() != "" {
			appName = cctx.AppName()
		}
		if cctx.InvocationID() != "" {
			invocationID = cctx.InvocationID()
		}
		if cctx.AgentName() != "" {
			agentName = cctx.AgentName()
		}
	}

	if knowledgeOp != "" {
		var attrs []attribute.KeyValue
		var edits map[string]string
		inherit := false
		if saved := retrievalCallerFromContext(ctx); saved != nil {
			// The client inherits known fields first. A nested retrieval uses
			// its parent's original values only as a last resort.
			inherit = knowledgeOp == vikingSpan
			if inherit && saved.initial != nil && parent != nil {
				edits = saved.changedAttributes(parentAttributes(ctx, parent))
			}
			attrs = []attribute.KeyValue{
				attribute.String(AttrGenAISessionID, saved.sessionID),
				attribute.String(AttrGenAIUserID, saved.userID),
				attribute.String(AttrGenAIAppName, saved.appName),
				attribute.String(AttrGenAIInvocationID, saved.invocationID),
				attribute.String(AttrGenAIAgentName, saved.agentName),
			}
		} else if parent != nil {
			attrs = parentAttributes(ctx, parent)
			inherit = knowledgeOp == vikingSpan && parent.Name() == retrievalSpan &&
				parent.InstrumentationScope().Name == InstrumentationName
			if inherit {
				// A reattached parent has no initial values to compare. An
				// explicitly empty alias still suppresses caller fallback.
				edits = visibleCallerAttributes(attrs)
				maps.DeleteFunc(edits, func(_ string, value string) bool { return value != "" })
			}
		}
		// Starting the retrieval wraps the ADK context and hides its methods.
		// The client must inherit the resolved caller before trying stale context keys.
		identity := func(key contextKey, caller, fallback string, keys ...string) string {
			// An explicit redaction can itself be empty or a placeholder.
			for _, attr := range keys {
				if value, ok := edits[attr]; ok {
					return value
				}
			}
			parentValue := getStringAttribute(attrs, keys[0], fallback)
			if inherit && parentValue != fallback {
				return parentValue
			}
			if caller != fallback {
				return caller
			}
			if value, ok := ctx.Value(key).(string); ok && value != "" {
				return value
			}
			return parentValue
		}
		sessionID = identity(ContextKeySessionID, sessionID, FallbackSessionID, AttrGenAISessionID, AttrSessionID)
		userID = identity(ContextKeyUserID, userID, FallbackUserID, AttrGenAIUserID, AttrUserID)
		appName = identity(ContextKeyAppName, appName, FallbackAppName, AttrGenAIAppName, AttrAppNameUnderline, AttrAppNameDot)
		invocationID = identity(ContextKeyInvocationID, invocationID, FallbackInvocationID, AttrGenAIInvocationID, AttrInvocationID)
		agentName = identity(ContextKeyAgentName, agentName, FallbackAgentName, AttrGenAIAgentName, AttrAgentName, AttrAgentNameDot)
	}

	return spanCaller{sessionID, userID, appName, invocationID, agentName}
}

func (p *veadkSpanProcessor) setSemanticAttributes(ctx context.Context, span sdktrace.ReadWriteSpan) {
	name := span.Name()
	kind := classifySemanticSpanKind(name)

	switch kind {
	case semanticSpanInvocation:
		p.applyInvocationSemanticAttributes(span)
	case semanticSpanAgent:
		p.applyAgentSemanticAttributes(span, name)
	case semanticSpanLLM:
		p.applyLLMSemanticAttributes(span)
	case semanticSpanTool:
		p.applyToolSemanticAttributes(span, name)
	}

	_ = ctx
}

func classifySemanticSpanKind(name string) semanticSpanKind {
	switch {
	case name == SpanInvocation:
		return semanticSpanInvocation
	case strings.HasPrefix(name, SpanPrefixInvokeAgent):
		return semanticSpanAgent
	case strings.HasPrefix(name, SpanPrefixGenerateContent) || name == SpanCallLLM:
		return semanticSpanLLM
	case strings.HasPrefix(name, SpanPrefixExecuteTool):
		return semanticSpanTool
	default:
		return semanticSpanUnknown
	}
}

func (p *veadkSpanProcessor) applyInvocationSemanticAttributes(span sdktrace.ReadWriteSpan) {
	span.SetAttributes(
		attribute.String(AttrGenAISpanKind, SpanKindWorkflow),
		attribute.String(AttrGenAIOperationName, OperationNameChain),
	)
}

func (p *veadkSpanProcessor) applyAgentSemanticAttributes(span sdktrace.ReadWriteSpan, spanName string) {
	agentName := strings.TrimPrefix(spanName, SpanPrefixInvokeAgent)
	if agentName == "" {
		agentName = FallbackAgentName
	}
	span.SetAttributes(
		attribute.String(AttrGenAISpanKind, SpanKindWorkflow),
		attribute.String(AttrGenAIOperationName, OperationNameChain),
		attribute.String(AttrGenAIAgentName, agentName),
		attribute.String(AttrAgentName, agentName),
		attribute.String(AttrAgentNameDot, agentName),
	)
}

func (p *veadkSpanProcessor) applyLLMSemanticAttributes(span sdktrace.ReadWriteSpan) {
	span.SetAttributes(
		attribute.String(AttrGenAISpanKind, SpanKindLLM),
		attribute.String(AttrGenAIOperationName, OperationNameChat),
		attribute.String(AttrGenAIRequestType, OperationNameChat),
	)
}

func (p *veadkSpanProcessor) applyToolSemanticAttributes(span sdktrace.ReadWriteSpan, spanName string) {
	toolName := strings.TrimPrefix(spanName, SpanPrefixExecuteTool)
	if toolName == "" {
		toolName = "<unknown_tool_name>"
	}
	span.SetAttributes(
		attribute.String(AttrGenAISpanKind, SpanKindTool),
		attribute.String(AttrGenAIOperationName, OperationNameExecuteTool),
		attribute.String(AttrGenAIToolName, toolName),
	)
}

func getStringAttribute(attrs []attribute.KeyValue, key, fallback string) string {
	for _, kv := range attrs {
		if string(kv.Key) == key {
			v := kv.Value.AsString()
			if v != "" {
				return v
			}
		}
	}
	return fallback
}

func (p *veadkSpanProcessor) recordToolTokenUsageFromSpanAttributes(span sdktrace.ReadOnlySpan, metricAttrs []attribute.KeyValue) {
	inputRaw := getStringAttribute(span.Attributes(), ADKAttrToolCallArgsName, "")
	outputRaw := getStringAttribute(span.Attributes(), ADKAttrToolResponseName, "")

	inputTokens := int64(len(inputRaw)) / 4
	outputTokens := int64(len(outputRaw)) / 4

	if inputTokens > 0 {
		RecordAPMPlusToolTokenUsage(context.Background(), inputTokens, append(metricAttrs, attribute.String(MetricAttrTokenType, TokenTypeInput))...)
	}
	if outputTokens > 0 {
		RecordAPMPlusToolTokenUsage(context.Background(), outputTokens, append(metricAttrs, attribute.String(MetricAttrTokenType, TokenTypeOutput))...)
	}
}
