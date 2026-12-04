// Copyright (c) 2026 Beijing Volcano Engine Technology Co., Ltd. and/or its affiliates.
// SPDX-License-Identifier: Apache-2.0

// A self-contained Agent server for testing an OTLP collector without model keys.
package main

import (
	"context"
	"flag"
	"fmt"
	"iter"
	"os"

	veagent "github.com/volcengine/veadk-go/v2/agent/llmagent"
	"github.com/volcengine/veadk-go/v2/apps"
	"github.com/volcengine/veadk-go/v2/apps/simple_app"
	"github.com/volcengine/veadk-go/v2/observability"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

type fixtureModel struct{}

func (fixtureModel) Name() string { return "otlp-fixture" }
func (m fixtureModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	// Synthetic counts exercise the usage contract; no external model is billed.
	responses := func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{
			Content: genai.NewContentFromText("otlp-agent-ok", "model"), TurnComplete: true,
			FinishReason: genai.FinishReasonStop,
			UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
				PromptTokenCount: 20, CandidatesTokenCount: 8, TotalTokenCount: 28, CachedContentTokenCount: 5,
			},
		}, nil)
	}
	return responses
}
func main() {
	port := flag.Int("port", 8000, "local HTTP port")
	flag.Parse()
	agentConfig := &veagent.Config{Config: llmagent.Config{Name: "otlp_agent", Model: fixtureModel{}}, ModelProvider: "fixture"}
	if observability.ModelTracingConfigured() {
		agentConfig.Model = observability.WrapModel(agentConfig.Model, observability.ModelTelemetryConfig{Provider: "fixture"})
		agentConfig.BeforeAgentCallbacks = append([]agent.BeforeAgentCallback{observability.AgentTelemetryCallback("fixture")}, agentConfig.BeforeAgentCallbacks...)
	}
	a, err := veagent.New(agentConfig)
	if err == nil {
		cfg := apps.DefaultApiConfig().SetHost("127.0.0.1").SetPort(*port)
		err = apps.Run(context.Background(), &apps.RunConfig{AgentLoader: agent.NewSingleLoader(a)}, simple_app.NewAgentkitSimpleApp(cfg))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "OTLP example failed")
		os.Exit(1)
	}
}
