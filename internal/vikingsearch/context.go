// Copyright (c) 2026 Beijing Volcano Engine Technology Co., Ltd. and/or its affiliates.
// SPDX-License-Identifier: Apache-2.0

// Package vikingsearch shares the legacy backend's response policy with the Viking client.
package vikingsearch

import "context"

// LegacyBackendContext marks one call from VikingKnowledgeBackend.Search.
// The client unwraps it before starting the request so nested searches stay strict.
type LegacyBackendContext struct{ context.Context }
