// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd. and/or its affiliates.
// SPDX-License-Identifier: Apache-2.0

// This example calls a real model. It does not start a mock model server.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"iter"
	"net/http"
	"os"
	"time"

	veagent "github.com/volcengine/veadk-go/v2/agent/llmagent"
	"github.com/volcengine/veadk-go/v2/knowledgebase"
	"github.com/volcengine/veadk-go/v2/knowledgebase/ktypes"
	"github.com/volcengine/veadk-go/v2/log"
	"github.com/volcengine/veadk-go/v2/runner"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

func main() {
	if err := run(); err != nil {
		log.Errorf("Agent failed: %v", err)
		os.Exit(1)
	}
}

func run() error {
	modelName := flag.String("model", "", "Model ID; empty uses the existing VeADK configuration")
	stream := flag.Bool("stream", true, "Use streaming model requests")
	image := flag.String("image", "", "Optional local PNG image to include with the question")
	schemaOnly := flag.Bool("schema-only", false, "Construct the Agent and print its tool schema without calling the model")
	flag.Parse()

	kb, err := knowledgebase.NewKnowledgeBase(ktypes.LocalBackend)
	if err != nil {
		return err
	}
	if err := kb.Backend.AddFromText([]string{"报销：测试公司员工报销申请截止日期为每月25日。"}); err != nil {
		return err
	}
	kb.Name = "expense_knowledge"
	kb.Description = "查询测试公司的报销制度。"
	transport := &requestTrace{base: http.DefaultTransport}
	cfg := &veagent.Config{
		Config: llmagent.Config{
			Name:        "expense_assistant",
			Description: "知识库工具兼容性验证助手",
			Instruction: "必须先调用 expense_knowledge，用 query=报销 检索制度，再根据工具返回内容回答。不要凭常识猜测截止日期。",
		},
		ModelName:       *modelName,
		ModelProvider:   "ark",
		ModelHTTPClient: &http.Client{Transport: transport, Timeout: 45 * time.Second},
		KnowledgeBase:   kb,
	}
	a, err := veagent.New(cfg)
	if err != nil {
		return err
	}
	decl := cfg.Tools[0].(interface {
		Declaration() *genai.FunctionDeclaration
	}).Declaration()
	schema, err := json.Marshal(decl.ParametersJsonSchema)
	if err != nil {
		return err
	}
	log.Infof("Agent=%s model=%s", a.Name(), cfg.ModelName)
	log.Infof("Knowledge tool schema: %s", schema)
	if *schemaOnly {
		return nil
	}

	parts := []*genai.Part{genai.NewPartFromText("请查公司知识库：员工报销申请截止日期是哪天？")}
	if *image != "" {
		data, err := os.ReadFile(*image)
		if err != nil {
			return fmt.Errorf("read PNG: %w", err)
		}
		if http.DetectContentType(data) != "image/png" {
			return errors.New("-image must be a PNG file")
		}
		parts = append(parts, genai.NewPartFromBytes(data, "image/png"))
	}
	r, err := runner.New(runner.Config{AppName: "knowledge_schema_repro", Agent: a, AutoCreateSession: true})
	if err != nil {
		return err
	}
	mode := agent.StreamingModeNone
	if *stream {
		mode = agent.StreamingModeSSE
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	log.Infof("User: 请查公司知识库：员工报销申请截止日期是哪天？")
	events := r.Run(ctx, "repro_user", "repro_session", genai.NewContentFromParts(parts, genai.RoleUser), agent.RunConfig{StreamingMode: mode})
	toolCalls, toolResults := 0, 0
	observed := iter.Seq2[*session.Event, error](func(yield func(*session.Event, error) bool) {
		for event, err := range events {
			if event != nil && event.Content != nil {
				for _, part := range event.Content.Parts {
					if part.FunctionCall != nil {
						toolCalls++
						log.Infof("Tool call: %s args=%v", part.FunctionCall.Name, part.FunctionCall.Args)
					}
					if part.FunctionResponse != nil {
						toolResults++
						log.Infof("Tool result: %s result=%v", part.FunctionResponse.Name, part.FunctionResponse.Response)
					}
				}
			}
			if !yield(event, err) {
				return
			}
		}
	})
	answer, err := runner.CollectFinalText(observed)
	log.Infof("Summary: model_requests=%d tool_calls=%d tool_results=%d", transport.requests, toolCalls, toolResults)
	if err != nil {
		return err
	}
	log.Infof("Assistant: %s", answer)
	if toolCalls == 0 || toolResults == 0 || answer == "" {
		return errors.New("acceptance failed: expected a knowledge tool call, a tool result, and a final answer")
	}
	return nil
}

// Log only tool schema types and status, never headers, credentials or URLs.
type requestTrace struct {
	base     http.RoundTripper
	requests int
}

func (t *requestTrace) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests++
	if t.requests > 4 {
		return nil, errors.New("model request limit reached (4)")
	}
	if req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
		var payload struct {
			Tools []struct {
				Function struct {
					Name       string         `json:"name"`
					Parameters map[string]any `json:"parameters"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, err
		}
		for _, tool := range payload.Tools {
			log.Infof("Model request #%d: tool=%s root_type=%v", t.requests, tool.Function.Name, tool.Function.Parameters["type"])
		}
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil {
		log.Infof("Model response #%d: HTTP %d", t.requests, resp.StatusCode)
	}
	return resp, err
}
