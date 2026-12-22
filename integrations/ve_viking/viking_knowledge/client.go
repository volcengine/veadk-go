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

package viking_knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"unicode/utf8"
	"weak"

	"github.com/volcengine/veadk-go/v2/integrations/ve_sign"
	"github.com/volcengine/veadk-go/v2/integrations/ve_viking"
	"github.com/volcengine/veadk-go/v2/internal/vikingsearch"
	"github.com/volcengine/veadk-go/v2/observability"
)

const (
	VikingKnowledgeService       = "air"
	DefaultRetrieveCount   int32 = 25
)

var (
	KnowledgeBaseDomain  = "api-knowledgebase.mlp.cn-beijing.volces.com"
	SearchKnowledgePath  = "/api/knowledge/collection/search_knowledge"
	CollectionDeletePath = "/api/knowledge/collection/delete"
	CollectionCreatePath = "/api/knowledge/collection/create"
	CollectionInfoPath   = "/api/knowledge/collection/info"
	DocumentAddPath      = "/api/knowledge/doc/add"
	DocumentDeletePath   = "/api/knowledge/doc/delete"
	DocumentListPath     = "/api/knowledge/doc/list"
	ChunkListPath        = "/api/knowledge/point/list"
)

// docs: https://www.volcengine.com/docs/84313/1254485?lang=zh#go-%E8%AF%AD%E8%A8%80%E8%B0%83%E7%94%A8%E5%85%A8%E6%B5%81%E7%A8%8B%E7%A4%BA%E4%BE%8B

type Client struct {
	*ve_viking.ClientConfig
}

func New(cfg *ve_viking.ClientConfig) (*Client, error) {
	cfg, err := ve_viking.NewConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{ClientConfig: cfg}, nil
}

func (c *Client) generateSearchKnowledgeReqParams(query string, topK int32, metadata map[string]any, rerank bool, chunkDiffusionCount int32) CollectionSearchKnowledgeRequest {
	retrieveCount := DefaultRetrieveCount
	if topK > DefaultRetrieveCount {
		retrieveCount = DefaultRetrieveCount
	}
	reqObj := CollectionSearchKnowledgeRequest{
		ResourceId:  c.ResourceID,
		Name:        c.Index,
		Project:     c.Project,
		Query:       query,
		Limit:       topK,
		DenseWeight: 0.5,
		Postprocessing: PostProcessing{
			RerankSwitch:        rerank,
			RetrieveCount:       retrieveCount,
			GetAttachmentLink:   true,
			ChunkGroup:          true,
			ChunkDiffusionCount: chunkDiffusionCount,
		},
	}
	if len(metadata) > 0 {
		reqObj.QueryParam = &QueryParamInfo{
			DocFilter: c.buildDocFilterQuery(metadata),
		}
	}
	return reqObj
}

func (c *Client) buildDocFilterQuery(metadata map[string]any) map[string]any {
	conds := make([]map[string]any, 0, len(metadata))
	for k, v := range metadata {
		conds = append(conds, map[string]any{
			"op":    "must",
			"field": k,
			"conds": normalizeDocFilterConds(v),
		})
	}
	if len(conds) == 1 {
		return conds[0]
	}
	return map[string]any{
		"op":    "and",
		"conds": conds,
	}
}

func normalizeDocFilterConds(value any) []any {
	if value == nil {
		return []any{nil}
	}
	if conds, ok := value.([]any); ok {
		return conds
	}

	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		conds := make([]any, 0, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			conds = append(conds, rv.Index(i).Interface())
		}
		return conds
	default:
		return []any{value}
	}
}

func (c *Client) SearchKnowledge(query string, topK int32, rerank bool, chunkDiffusionCount int32, metadata map[string]any) (*CollectionSearchKnowledgeResponse, error) {
	result, err := c.searchKnowledge(context.Background(), query, topK, rerank, chunkDiffusionCount, metadata, true)
	if result == nil {
		return nil, err
	}
	return result.CollectionSearchKnowledgeResponse, err
}

// SearchResult retains the presence of optional numeric hit fields without
// changing the existing client's value-typed response fields.
type SearchResult struct {
	*CollectionSearchKnowledgeResponse

	// Index optional fields by hit identity. Filtering or reordering ResultList
	// must neither move scores between hits nor keep removed documents alive.
	fields map[weak.Pointer[CollectionSearchResponseItem]]hitFields
}

type hitFields struct {
	score, rerankScore *float64
	chunkID            *int
	invalidPointID     bool
}

type searchPointID struct {
	value   string
	invalid bool
}

// encoding/json replaces malformed UTF-8 and unpaired surrogates with U+FFFD.
// Count only replacement characters explicitly present in the wire value.
func (p *searchPointID) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(raw, []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(raw, &p.value); err != nil {
		return err
	}
	decoded := strings.Count(p.value, "\uFFFD")
	p.invalid = false
	if decoded == 0 {
		return nil
	}
	explicit := bytes.Count(raw, []byte("\uFFFD"))
	for {
		_, escape, found := bytes.Cut(raw, []byte{'\\'})
		if !found {
			break
		}
		if len(escape) >= 5 && bytes.EqualFold(escape[:5], []byte("ufffd")) {
			explicit++
		}
		raw = escape[1:] // Skip the escaped byte, including a literal backslash.
	}
	p.invalid = decoded != explicit
	return nil
}

// Decode once. The shallower wire fields shadow the value fields so the
// legacy response still exposes numbers and new callers can detect absence.
type searchHit struct {
	CollectionSearchResponseItem
	PointID     searchPointID `json:"point_id"`
	Score       *float64      `json:"score"`
	RerankScore *float64      `json:"rerank_score"`
	ChunkID     *int          `json:"chunk_id"`
}

func decodeSearchResult(body []byte) (*SearchResult, error) {
	var wire *struct {
		CollectionSearchKnowledgeResponse
		Data *struct {
			CollectionSearchKnowledgeResponseData
			Hits []*searchHit `json:"result_list"`
		} `json:"data"`
	}
	if err := ve_viking.ParseJsonUseNumber(body, &wire); err != nil || wire == nil {
		return nil, err
	}
	// Return independent public structs. Otherwise a pointer into the wire
	// response would retain its hidden Hits slice after ResultList is cleared.
	response := wire.CollectionSearchKnowledgeResponse
	r := &SearchResult{CollectionSearchKnowledgeResponse: &response}
	if wire.Data == nil {
		return r, nil
	}
	data := wire.Data.CollectionSearchKnowledgeResponseData
	r.Data = &data
	hits := wire.Data.Hits
	if hits == nil {
		return r, nil
	}
	data.ResultList = make([]*CollectionSearchResponseItem, len(hits))
	r.fields = make(map[weak.Pointer[CollectionSearchResponseItem]]hitFields, len(hits))
	for i, h := range hits {
		if h == nil {
			continue
		}
		item := &h.CollectionSearchResponseItem
		item.PointId = h.PointID.value
		r.fields[weak.Make(item)] = hitFields{
			score: h.Score, rerankScore: h.RerankScore, chunkID: h.ChunkID,
			invalidPointID: h.PointID.invalid,
		}
		if h.Score != nil {
			item.Score = *h.Score
		}
		if h.RerankScore != nil {
			item.RerankScore = *h.RerankScore
		}
		if h.ChunkID != nil {
			item.ChunkId = *h.ChunkID
		}
		r.Data.ResultList[i] = item
	}
	return r, nil
}

// Validate checks the result shape before converting successful hits. Keep
// the legacy client's raw return value intact, including business failures.
func (r *SearchResult) Validate() error {
	if r == nil || r.CollectionSearchKnowledgeResponse == nil || r.Data == nil {
		return errors.New("missing Viking search data")
	}
	for _, item := range r.Data.ResultList {
		if item == nil {
			return errors.New("missing Viking search hit")
		}
	}
	return nil
}

func (r *SearchResult) hit(i int) (*CollectionSearchResponseItem, hitFields) {
	if r == nil || r.CollectionSearchKnowledgeResponse == nil || r.Data == nil || i < 0 || i >= len(r.Data.ResultList) {
		return nil, hitFields{}
	}
	item := r.Data.ResultList[i]
	return item, r.fields[weak.Make(item)]
}

// Score reports the original score of the current hit, including an explicit zero.
func (r *SearchResult) Score(i int) (float64, bool) {
	_, fields := r.hit(i)
	if fields.score == nil {
		return 0, false
	}
	return *fields.score, true
}

// PointID reports a usable ID without changing the legacy decoded string.
func (r *SearchResult) PointID(i int) (string, bool) {
	item, fields := r.hit(i)
	if item == nil || fields.invalidPointID || !utf8.ValidString(item.PointId) || strings.TrimSpace(item.PointId) == "" {
		return "", false
	}
	return item.PointId, true
}

func (r *SearchResult) preview(limit int) []map[string]any {
	hits := make([]map[string]any, 0, limit)
	for i, item := range r.Data.ResultList[:min(limit, len(r.Data.ResultList))] {
		h := map[string]any{}
		pointID, _ := r.PointID(i)
		for key, id := range map[string]string{"point_id": pointID, "doc_id": item.DocInfo.Docid} {
			if len(id) <= 256*utf8.UTFMax && utf8.ValidString(id) && utf8.RuneCountInString(id) <= 256 && strings.TrimSpace(id) != "" {
				h[key] = id
			}
		}
		n := r.fields[weak.Make(item)]
		if n.score != nil {
			h["score"] = *n.score
		}
		if n.rerankScore != nil {
			h["rerank_score"] = *n.rerankScore
		}
		if n.chunkID != nil {
			h["chunk_id"] = *n.chunkID
		}
		hits = append(hits, h)
	}
	return hits
}

// SearchKnowledgeWithContext propagates cancellation and the calling span.
// A malformed success response returns an error. Nonzero business codes
// remain available on the result and may have no data.
func (c *Client) SearchKnowledgeWithContext(ctx context.Context, query string, topK int32, rerank bool, chunkDiffusionCount int32, metadata map[string]any) (*SearchResult, error) {
	return c.searchKnowledge(ctx, query, topK, rerank, chunkDiffusionCount, metadata, false)
}

func (c *Client) searchKnowledge(ctx context.Context, query string, topK int32, rerank bool, chunkDiffusionCount int32, metadata map[string]any, legacyClient bool) (result *SearchResult, err error) {
	backendCtx, legacyBackend := ctx.(vikingsearch.LegacyBackendContext)
	if legacyBackend {
		ctx = backendCtx.Context
	}
	collection := c.Index
	if collection == "" {
		collection = "<unknown_collection>"
	}
	ctx, finish := observability.StartVikingKnowledgeSearch(ctx, collection, query, topK)
	var responseError error
	defer func() {
		p := recover()
		if err != nil {
			responseError = err
		}
		finish(responseError, p != nil, result.preview)
		if p != nil {
			panic(p)
		}
	}()

	searchKnowledgeReqParams := c.generateSearchKnowledgeReqParams(query, topK, metadata, rerank, chunkDiffusionCount)

	respBody, err := ve_sign.VeRequest{
		AK:      c.AK,
		SK:      c.SK,
		Method:  http.MethodPost,
		Host:    KnowledgeBaseDomain,
		Path:    SearchKnowledgePath,
		Service: VikingKnowledgeService,
		Region:  c.Region,
		Header:  ve_viking.BuildHeaders(c.ClientConfig),
		Body:    searchKnowledgeReqParams,
	}.DoRequestWithContext(ctx, nil)
	if err != nil {
		return nil, err
	}
	// Both legacy APIs read just the first value. Only the legacy client
	// returns raw results without enforcing their shape below.
	if !legacyClient && !legacyBackend && !json.Valid(respBody) {
		return nil, errors.New("invalid Viking search response JSON")
	}
	result, err = decodeSearchResult(respBody)
	if err != nil {
		return nil, err
	}
	if result != nil && result.Code != ve_viking.VikingKnowledgeBaseSuccessCode {
		responseError = observability.ErrVikingBusiness
	} else if responseError = result.Validate(); responseError != nil && !legacyClient {
		return nil, responseError
	}
	return result, nil
}

func (c *Client) CollectionDelete() (*ve_viking.CommonResponse, error) {
	respBody, err := ve_sign.VeRequest{
		AK:      c.AK,
		SK:      c.SK,
		Method:  http.MethodPost,
		Host:    KnowledgeBaseDomain,
		Path:    CollectionDeletePath,
		Service: VikingKnowledgeService,
		Region:  c.Region,
		Header:  ve_viking.BuildHeaders(c.ClientConfig),
		Body: CollectionNameProjectRequest{
			Name:    c.Index,
			Project: c.Project,
		},
	}.DoRequest()
	if err != nil {
		return nil, err
	}
	var resp *ve_viking.CommonResponse
	err = ve_viking.ParseJsonUseNumber(respBody, &resp)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (c *Client) CollectionCreate(descriptions ...string) (*ve_viking.CommonResponse, error) {
	var description string
	if len(descriptions) == 0 || descriptions[0] == "" {
		description = "Created by Volcengine Agent Development Kit (VeADK)."
	} else {
		description = descriptions[0]
	}
	respBody, err := ve_sign.VeRequest{
		AK:      c.AK,
		SK:      c.SK,
		Method:  http.MethodPost,
		Host:    KnowledgeBaseDomain,
		Path:    CollectionCreatePath,
		Service: VikingKnowledgeService,
		Region:  c.Region,
		Header:  ve_viking.BuildHeaders(c.ClientConfig),
		Body: CollectionCreateRequest{
			Name:        c.Index,
			Project:     c.Project,
			Description: description,
		},
	}.DoRequest()
	if err != nil {
		return nil, err
	}
	var resp *ve_viking.CommonResponse
	err = ve_viking.ParseJsonUseNumber(respBody, &resp)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (c *Client) CollectionInfo() (*ve_viking.CommonResponse, error) {
	respBody, err := ve_sign.VeRequest{
		AK:      c.AK,
		SK:      c.SK,
		Method:  http.MethodPost,
		Host:    KnowledgeBaseDomain,
		Path:    CollectionInfoPath,
		Service: VikingKnowledgeService,
		Region:  c.Region,
		Header:  ve_viking.BuildHeaders(c.ClientConfig),
		Body: CollectionNameProjectRequest{
			Name:    c.Index,
			Project: c.Project,
		},
	}.DoRequest()
	if err != nil && len(respBody) == 0 {
		return nil, err
	}
	var resp *ve_viking.CommonResponse
	err = ve_viking.ParseJsonUseNumber(respBody, &resp)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (c *Client) DocumentAddTOS(tosPath string) (*ve_viking.CommonResponse, error) {
	respBody, err := ve_sign.VeRequest{
		AK:      c.AK,
		SK:      c.SK,
		Method:  http.MethodPost,
		Host:    KnowledgeBaseDomain,
		Path:    DocumentAddPath,
		Service: VikingKnowledgeService,
		Region:  c.Region,
		Header:  ve_viking.BuildHeaders(c.ClientConfig),
		Body: DocumentAddRequest{
			CollectionName: c.Index,
			Project:        c.Project,
			AddType:        "tos",
			TosPath:        tosPath,
		},
	}.DoRequest()
	if err != nil {
		return nil, err
	}
	var resp *ve_viking.CommonResponse
	err = ve_viking.ParseJsonUseNumber(respBody, &resp)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (c *Client) DocumentDelete(docID string) (*ve_viking.CommonResponse, error) {
	respBody, err := ve_sign.VeRequest{
		AK:      c.AK,
		SK:      c.SK,
		Method:  http.MethodPost,
		Host:    KnowledgeBaseDomain,
		Path:    DocumentDeletePath,
		Service: VikingKnowledgeService,
		Region:  c.Region,
		Header:  ve_viking.BuildHeaders(c.ClientConfig),
		Body: DocumentDeleteRequest{
			CollectionName: c.Index,
			Project:        c.Project,
			DocID:          docID,
		},
	}.DoRequest()
	if err != nil {
		return nil, err
	}
	var resp *ve_viking.CommonResponse
	err = ve_viking.ParseJsonUseNumber(respBody, &resp)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (c *Client) DocumentList(offset int32, limit int32) (*DocumentListResponse, error) {
	respBody, err := ve_sign.VeRequest{
		AK:      c.AK,
		SK:      c.SK,
		Method:  http.MethodPost,
		Host:    KnowledgeBaseDomain,
		Path:    DocumentListPath,
		Service: VikingKnowledgeService,
		Region:  c.Region,
		Header:  ve_viking.BuildHeaders(c.ClientConfig),
		Body: CommonListRequest{
			CollectionName: c.Index,
			Project:        c.Project,
			Offset:         offset,
			Limit:          limit,
		},
	}.DoRequest()
	if err != nil {
		return nil, err
	}
	var resp *DocumentListResponse
	err = ve_viking.ParseJsonUseNumber(respBody, &resp)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (c *Client) ChunkList(offset int32, limit int32) (*ChunkListResponse, error) {
	respBody, err := ve_sign.VeRequest{
		AK:      c.AK,
		SK:      c.SK,
		Method:  http.MethodPost,
		Host:    KnowledgeBaseDomain,
		Path:    ChunkListPath,
		Service: VikingKnowledgeService,
		Region:  c.Region,
		Header:  ve_viking.BuildHeaders(c.ClientConfig),
		Body: CommonListRequest{
			CollectionName: c.Index,
			Project:        c.Project,
			Offset:         offset,
			Limit:          limit,
		},
	}.DoRequest()
	if err != nil {
		return nil, err
	}
	var resp *ChunkListResponse
	err = ve_viking.ParseJsonUseNumber(respBody, &resp)
	if err != nil {
		return nil, err
	}
	return resp, nil
}
