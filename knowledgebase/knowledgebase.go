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

package knowledgebase

import (
	"context"
	"errors"
	"fmt"

	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/local_knowledge_backend"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/opensearch_knowledge_backend"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/redis_knowledge_backend"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/viking_knowledge_backend"
	_interface "github.com/volcengine/veadk-go/v2/knowledgebase/interface"
	"github.com/volcengine/veadk-go/v2/knowledgebase/ktypes"
	"github.com/volcengine/veadk-go/v2/observability"
)

var (
	ErrInvalidKnowledgeBackend       = errors.New("invalid knowledge backend type")
	ErrInvalidKnowledgeBackendConfig = errors.New("invalid knowledge backend config type")
)

const (
	DefaultName        = "knowledge_base"
	DefaultDescription = `This is a knowledge base. You can use it to answer questions. If any questions need you to look up the knowledge base, you should call knowledge_base function with a query.`
)

type KnowledgeBase struct {
	Name          string
	Description   string
	Backend       _interface.KnowledgeBackend
	BackendConfig any
}

func getKnowledgeBackend(backend string, backendConfig any) (_interface.KnowledgeBackend, error) {
	switch backend {
	case ktypes.LocalBackend:
		if backendConfig == nil {
			return local_knowledge_backend.NewLocalKnowledgeBackend(nil)
		}
		if config, ok := backendConfig.(*local_knowledge_backend.Config); ok {
			return local_knowledge_backend.NewLocalKnowledgeBackend(config)
		}
		return nil, ErrInvalidKnowledgeBackendConfig
	case ktypes.VikingBackend:
		if config, ok := backendConfig.(*viking_knowledge_backend.Config); ok {
			return viking_knowledge_backend.NewVikingKnowledgeBackend(config)
		}
		return nil, ErrInvalidKnowledgeBackendConfig
	case ktypes.OpensearchBackend:
		if config, ok := backendConfig.(*opensearch_knowledge_backend.Config); ok {
			return opensearch_knowledge_backend.NewOpenSearchKnowledgeBackend(config)
		}
		return nil, ErrInvalidKnowledgeBackendConfig
	case ktypes.RedisBackend:
		if config, ok := backendConfig.(*redis_knowledge_backend.Config); ok {
			return redis_knowledge_backend.NewRedisKnowledgeBackend(config)
		}
		return nil, ErrInvalidKnowledgeBackendConfig
	default:
		return nil, fmt.Errorf("%w: %s", ErrInvalidKnowledgeBackend, backend)
	}
}

func NewKnowledgeBase(backend any, opts ...Option) (*KnowledgeBase, error) {
	var err error

	knowledge := &KnowledgeBase{}
	for _, o := range opts {
		o(knowledge)
	}
	if knowledge.Name == "" {
		knowledge.Name = DefaultName
	}
	if knowledge.Description == "" {
		knowledge.Description = DefaultDescription
	}
	switch b := backend.(type) {
	case _interface.KnowledgeBackend:
		knowledge.Backend = b
	case string:
		knowledge.Backend, err = getKnowledgeBackend(b, knowledge.BackendConfig)
		if err != nil {
			return nil, err
		}
	default:
		return nil, ErrInvalidKnowledgeBackend
	}
	return knowledge, nil
}

// Search preserves the caller's trace and cancellation for built-in backends.
// Dispatch on concrete types so promoted methods never bypass a custom
// backend's Search override.
func (k *KnowledgeBase) Search(ctx context.Context, query string, opts ...map[string]any) (entries []ktypes.KnowledgeEntry, err error) {
	switch b := k.Backend.(type) {
	case *local_knowledge_backend.LocalKnowledgeBackend:
		return b.SearchWithContext(ctx, query, opts...)
	case *redis_knowledge_backend.RedisKnowledgeBackend:
		return b.SearchWithContext(ctx, query, opts...)
	case *opensearch_knowledge_backend.OpenSearchKnowledgeBackend:
		return b.SearchWithContext(ctx, query, opts...)
	case *viking_knowledge_backend.VikingKnowledgeBackend:
		return b.SearchWithContext(ctx, query, opts...)
	}
	_, finish := observability.StartKnowledgeRetrieval(ctx, "custom", query, 0)
	defer finish(&entries, &err)
	return k.Backend.Search(query, opts...) //nolint:staticcheck // SA1019: Custom backends implement the original interface.
}
