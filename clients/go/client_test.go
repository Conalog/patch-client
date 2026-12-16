package patchclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (fn roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

type contextBody struct{ ctx context.Context }

func (body contextBody) Read([]byte) (int, error) { <-body.ctx.Done(); return 0, body.ctx.Err() }
func (contextBody) Close() error                  { return nil }

type blockedReader struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (reader *blockedReader) Read([]byte) (int, error) {
	reader.once.Do(func() { close(reader.started) })
	<-reader.release
	return 0, io.EOF
}

func TestGetPlantListBuildsV3PathAndHeaders(t *testing.T) {
	var gotAuth string
	var gotAccountType string
	var gotPath string
	var gotQuery string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAccountType = r.Header.Get("Account-Type")
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	client.SetAccessToken("token-value")
	client.SetAccountType(AccountTypeManager)

	_, err := client.GetPlantList(context.Background(), map[string]string{"page": "1", "size": "20"}, nil)
	if err != nil {
		t.Fatalf("GetPlantList returned error: %v", err)
	}

	if gotPath != "/api/v3/plants" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotQuery != "page=1&size=20" && gotQuery != "size=20&page=1" {
		t.Fatalf("unexpected query: %s", gotQuery)
	}
	if gotAuth != "Bearer token-value" {
		t.Fatalf("unexpected Authorization header: %s", gotAuth)
	}
	if gotAccountType != "manager" {
		t.Fatalf("unexpected Account-Type header: %s", gotAccountType)
	}
}

func TestGetPlantDetailsPreservesEscapedPathSegment(t *testing.T) {
	var gotRequestURI string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRequestURI = r.RequestURI
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	_, err := client.GetPlantDetails(context.Background(), "unit/a", nil)
	if err != nil {
		t.Fatalf("GetPlantDetails returned error: %v", err)
	}

	if gotRequestURI != "/api/v3/plants/unit%2Fa" {
		t.Fatalf("unexpected request URI: %s", gotRequestURI)
	}
}

func TestV4BlueprintReturnsNotModifiedWithETag(t *testing.T) {
	var path, date, etag string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, date, etag = r.URL.Path, r.URL.Query().Get("date"), r.Header.Get("If-None-Match")
		w.Header().Set("ETag", "\"v1\"")
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	client.SetAccessToken("token-value")
	client.SetAccountType(AccountTypeManager)
	response, err := client.GetV4PlantBlueprint(context.Background(), "plant-1", "2026-01-01", &RequestOptions{Headers: map[string]string{"If-None-Match": "\"v1\""}})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/api/v4/plants/plant-1/blueprint" || date != "2026-01-01" || etag != "\"v1\"" {
		t.Fatalf("path=%s date=%s etag=%s", path, date, etag)
	}
	if response.StatusCode != http.StatusNotModified || response.ETag != "\"v1\"" || response.Body != nil {
		t.Fatalf("unexpected response: %+v", response)
	}
}

func TestV4BlueprintRejectsOmittedAccountType(t *testing.T) {
	client := NewClient("https://example.invalid")
	client.SetAccessToken("token-value")
	client.SetAccountType(AccountTypeManager)
	_, err := client.GetV4PlantBlueprint(
		context.Background(),
		"plant-1",
		"2026-01-01",
		&RequestOptions{OmitAccountType: true},
	)
	if err == nil || !strings.Contains(err.Error(), "Account-Type") {
		t.Fatalf("expected Account-Type validation error, got %v", err)
	}
}

func TestFileUploadBytesUsesOffsetHeaders(t *testing.T) {
	var gotOffset, gotContext, gotContentType, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		gotOffset, gotContext, gotContentType, gotBody = r.Header.Get("Upload-Offset"), r.Header.Get("Upload-Context"), r.Header.Get("Content-Type"), string(data)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL).FileUploadBytes(context.Background(), "session/1", "ctx", "4", []byte("data"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if gotOffset != "4" || gotContext != "ctx" || gotContentType != "application/offset+octet-stream" || gotBody != "data" {
		t.Fatalf("offset=%s context=%s content-type=%s body=%q", gotOffset, gotContext, gotContentType, gotBody)
	}

	client := NewClient("https://example.invalid")
	invalid := []struct {
		sessionID, context, offset string
		data                       []byte
	}{
		{"", "ctx", "0", []byte("x")},
		{"session", strings.Repeat("x", 8193), "0", []byte("x")},
		{"session", "ctx", "-1", []byte("x")},
		{"session", "ctx", "0", nil},
		{"session", "ctx", "0", make([]byte, maxFileUploadChunkBytes+1)},
	}
	for _, tc := range invalid {
		if _, err := client.FileUploadBytes(context.Background(), tc.sessionID, tc.context, tc.offset, tc.data, nil); err == nil {
			t.Fatalf("expected validation error for session=%q context_len=%d offset=%q data_len=%d", tc.sessionID, len(tc.context), tc.offset, len(tc.data))
		}
	}
}

func TestAttachmentDownloadSupportsOptionalThumb(t *testing.T) {
	var thumbs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		thumbs = append(thumbs, r.URL.Query().Get("thumb"))
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("\"ok\""))
		}
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	if _, err := client.FieldworkAttachmentDownload(context.Background(), "w", "key", "1", "sig", nil, "512x512f"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.FieldworkAttachmentDownloadHead(context.Background(), "w", "key", "1", "sig", nil, "512x512f"); err != nil {
		t.Fatal(err)
	}
	if len(thumbs) != 2 || thumbs[0] != "512x512f" || thumbs[1] != "512x512f" {
		t.Fatalf("unexpected thumbs: %v", thumbs)
	}
}

func TestSetDefaultHeaderIsApplied(t *testing.T) {
	var gotCustom string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCustom = r.Header.Get("X-Custom")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	client.SetDefaultHeader("X-Custom", "yes")

	_, err := client.GetPlantList(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("GetPlantList returned error: %v", err)
	}

	if gotCustom != "yes" {
		t.Fatalf("unexpected custom header: %s", gotCustom)
	}
}

func TestGetPlantListAcceptsNilContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	_, err := client.GetPlantList(nil, nil, nil)
	if err != nil {
		t.Fatalf("GetPlantList returned error with nil context: %v", err)
	}
}

func TestGetPlantListWithNilHTTPClientUsesFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	client.HTTPClient = nil

	_, err := client.GetPlantList(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("GetPlantList returned error with nil HTTPClient: %v", err)
	}
}

func TestDoJSONParsesProblemJSONContentType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "bad request"})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	out, err := client.GetPlantList(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("GetPlantList returned error: %v", err)
	}

	got, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("expected map response, got %T (%v)", out, out)
	}
	if got["error"] != "bad request" {
		t.Fatalf("unexpected error value: %v", got["error"])
	}
}

func TestDoJSONFailsWhenResponseExceedsLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(strings.Repeat("a", 64)))
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	client.SetMaxResponseBytes(16)

	_, err := client.GetPlantList(context.Background(), nil, nil)
	if err == nil {
		t.Fatal("expected size limit error, got nil")
	}
	if !strings.Contains(err.Error(), "response body exceeds") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDoJSONNon2xxKeepsPatchClientErrorWhenBodyExceedsLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(strings.Repeat("x", 64)))
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	client.SetMaxResponseBytes(16)

	_, err := client.GetPlantList(context.Background(), nil, nil)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	patchErr, ok := err.(*PatchClientError)
	if !ok {
		t.Fatalf("expected PatchClientError, got %T (%v)", err, err)
	}
	if patchErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("unexpected status code: %d", patchErr.StatusCode)
	}
	if len(patchErr.Body) != 16 {
		t.Fatalf("expected truncated body length 16, got %d", len(patchErr.Body))
	}
}

func TestReadBodyWithLimitHandlesMaxInt64WithoutOverflow(t *testing.T) {
	payload, overflowed, err := readBodyWithLimit(strings.NewReader("abc"), maxInt64)
	if err != nil {
		t.Fatalf("readBodyWithLimit returned error: %v", err)
	}
	if overflowed {
		t.Fatal("unexpected overflow marker for small body with max limit")
	}
	if string(payload) != "abc" {
		t.Fatalf("unexpected payload: %q", string(payload))
	}
}

func TestLatestV3OperationPaths(t *testing.T) {
	ctx := context.Background()
	payload := map[string]any{"ok": true}
	tests := []struct {
		name   string
		method string
		path   string
		query  string
		call   func(*Client) (any, error)
	}{
		{
			name:   "ListOAuthMethods",
			method: http.MethodGet,
			path:   "/api/v3/account/auth-methods",
			query:  "provider=google",
			call: func(c *Client) (any, error) {
				return c.ListOAuthMethods(ctx, map[string]string{"provider": "google"}, nil)
			},
		},
		{
			name:   "ListCombinerModelInfo",
			method: http.MethodGet,
			path:   "/api/v3/model-info/combiners",
			call: func(c *Client) (any, error) {
				return c.ListCombinerModelInfo(ctx, nil)
			},
		},
		{
			name:   "ListInverterModelInfo",
			method: http.MethodGet,
			path:   "/api/v3/model-info/inverters",
			call: func(c *Client) (any, error) {
				return c.ListInverterModelInfo(ctx, nil)
			},
		},
		{
			name:   "ListModuleModelInfo",
			method: http.MethodGet,
			path:   "/api/v3/model-info/modules",
			call: func(c *Client) (any, error) {
				return c.ListModuleModelInfo(ctx, nil)
			},
		},
		{
			name:   "AssignPlantPermission",
			method: http.MethodPost,
			path:   "/api/v3/orgs/org%2F1/plants/plant%2F1/permissions/grant",
			call: func(c *Client) (any, error) {
				return c.AssignPlantPermission(ctx, "org/1", "plant/1", payload, nil)
			},
		},
		{
			name:   "RemovePlantPermission",
			method: http.MethodPost,
			path:   "/api/v3/orgs/org%2F1/plants/plant%2F1/permissions/revoke",
			call: func(c *Client) (any, error) {
				return c.RemovePlantPermission(ctx, "org/1", "plant/1", payload, nil)
			},
		},
		{
			name:   "ListPlantBlueprints",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/blueprints",
			call: func(c *Client) (any, error) {
				return c.ListPlantBlueprints(ctx, "plant/1", nil)
			},
		},
		{
			name:   "RecordPlantBlueprint",
			method: http.MethodPost,
			path:   "/api/v3/plants/plant%2F1/blueprints/record",
			call: func(c *Client) (any, error) {
				return c.RecordPlantBlueprint(ctx, "plant/1", payload, nil)
			},
		},
		{
			name:   "GetPlantBlueprintData",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/blueprints/bp%2F1",
			call: func(c *Client) (any, error) {
				return c.GetPlantBlueprintData(ctx, "plant/1", "bp/1", nil)
			},
		},
		{
			name:   "ListPlantComments",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/comments",
			call: func(c *Client) (any, error) {
				return c.ListPlantComments(ctx, "plant/1", nil)
			},
		},
		{
			name:   "StartPlantCommentThread",
			method: http.MethodPost,
			path:   "/api/v3/plants/plant%2F1/comments/start_thread",
			call: func(c *Client) (any, error) {
				return c.StartPlantCommentThread(ctx, "plant/1", payload, nil)
			},
		},
		{
			name:   "EditPlantComment",
			method: http.MethodPost,
			path:   "/api/v3/plants/plant%2F1/comments/comment%2F1/edit",
			call: func(c *Client) (any, error) {
				return c.EditPlantComment(ctx, "plant/1", "comment/1", payload, nil)
			},
		},
		{
			name:   "ReplyPlantComment",
			method: http.MethodPost,
			path:   "/api/v3/plants/plant%2F1/comments/comment%2F1/reply",
			call: func(c *Client) (any, error) {
				return c.ReplyPlantComment(ctx, "plant/1", "comment/1", payload, nil)
			},
		},
		{
			name:   "ChangePlantCommentState",
			method: http.MethodPost,
			path:   "/api/v3/plants/plant%2F1/comments/comment%2F1/state",
			call: func(c *Client) (any, error) {
				return c.ChangePlantCommentState(ctx, "plant/1", "comment/1", payload, nil)
			},
		},
		{
			name:   "ListPlantFilters",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/filters",
			call: func(c *Client) (any, error) {
				return c.ListPlantFilters(ctx, "plant/1", nil)
			},
		},
		{
			name:   "CreatePlantFilter",
			method: http.MethodPost,
			path:   "/api/v3/plants/plant%2F1/filters/create",
			call: func(c *Client) (any, error) {
				return c.CreatePlantFilter(ctx, "plant/1", payload, nil)
			},
		},
		{
			name:   "DeletePlantFilter",
			method: http.MethodDelete,
			path:   "/api/v3/plants/plant%2F1/filters/filter%2F1",
			call: func(c *Client) (any, error) {
				return c.DeletePlantFilter(ctx, "plant/1", "filter/1", nil)
			},
		},
		{
			name:   "RenamePlantFilter",
			method: http.MethodPost,
			path:   "/api/v3/plants/plant%2F1/filters/filter%2F1/rename",
			call: func(c *Client) (any, error) {
				return c.RenamePlantFilter(ctx, "plant/1", "filter/1", payload, nil)
			},
		},
		{
			name:   "GetPlantAnomalyTimeline",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/indicator/anomaly",
			query:  "date=2026-06-15",
			call: func(c *Client) (any, error) {
				return c.GetPlantAnomalyTimeline(ctx, "plant/1", "2026-06-15", nil)
			},
		},
		{
			name:   "GetPlantAnomalyLogs",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/indicator/anomaly/logs",
			query:  "date=2026-06-15&severity=high",
			call: func(c *Client) (any, error) {
				return c.GetPlantAnomalyLogs(ctx, "plant/1", "2026-06-15", map[string]string{"severity": "high"}, nil)
			},
		},
		{
			name:   "FilterPlantAnomalyLogs",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/indicator/anomaly/logs/filter",
			query:  "date=2026-06-15&type=hotspot",
			call: func(c *Client) (any, error) {
				return c.FilterPlantAnomalyLogs(ctx, "plant/1", "2026-06-15", map[string]string{"type": "hotspot"}, nil)
			},
		},
		{
			name:   "GetPlantAnomalySnapshots",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/indicator/anomaly/snapshots",
			query:  "date=2026-06-15&map_id=map1",
			call: func(c *Client) (any, error) {
				return c.GetPlantAnomalySnapshots(ctx, "plant/1", "2026-06-15", map[string]string{"map_id": "map1"}, nil)
			},
		},
		{
			name:   "GetDeviceState",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/indicator/device-state",
			query:  "date=2026-06-15&fields=all",
			call: func(c *Client) (any, error) {
				return c.GetDeviceState(ctx, "plant/1", "2026-06-15", map[string]string{"fields": "all"}, nil)
			},
		},
		{
			name:   "GetPlantRegistryTimeline",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/registry",
			query:  "date=2024-01-24",
			call: func(c *Client) (any, error) {
				return c.GetPlantRegistryTimeline(ctx, "plant/1", "2024-01-24", nil)
			},
		},
		{
			name:   "GetPlantRegistryLogs",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/registry/logs",
			query:  "asset_id=a1&date=2024-01-24",
			call: func(c *Client) (any, error) {
				return c.GetPlantRegistryLogs(ctx, "plant/1", "2024-01-24", map[string]string{"asset_id": "a1"}, nil)
			},
		},
		{
			name:   "FilterPlantRegistryLogs",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/registry/logs/filter",
			query:  "asset_type=device",
			call: func(c *Client) (any, error) {
				return c.FilterPlantRegistryLogs(ctx, "plant/1", map[string]string{"asset_type": "device"}, nil)
			},
		},
		{
			name:   "RegisterAssetToPlant",
			method: http.MethodPost,
			path:   "/api/v3/plants/plant%2F1/registry/register",
			call: func(c *Client) (any, error) {
				return c.RegisterAssetToPlant(ctx, "plant/1", payload, nil)
			},
		},
		{
			name:   "GetPlantRegistrySnapshots",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/registry/snapshots",
			query:  "date=2024-01-24&map_id=m1",
			call: func(c *Client) (any, error) {
				return c.GetPlantRegistrySnapshots(ctx, "plant/1", "2024-01-24", map[string]string{"map_id": "m1"}, nil)
			},
		},
		{
			name:   "GetPlantRegistryStat",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/registry/stat",
			query:  "date=2024-01-24",
			call: func(c *Client) (any, error) {
				return c.GetPlantRegistryStat(ctx, "plant/1", "2024-01-24", nil)
			},
		},
		{
			name:   "UnregisterAssetFromPlant",
			method: http.MethodPost,
			path:   "/api/v3/plants/plant%2F1/registry/unregister",
			call: func(c *Client) (any, error) {
				return c.UnregisterAssetFromPlant(ctx, "plant/1", payload, nil)
			},
		},
		{
			name:   "GetPlantWeatherForecast",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/weather/forecast",
			query:  "days=7",
			call: func(c *Client) (any, error) {
				return c.GetPlantWeatherForecast(ctx, "plant/1", map[string]string{"days": "7"}, nil)
			},
		},
		{
			name:   "GetPlantWeatherObserved",
			method: http.MethodGet,
			path:   "/api/v3/plants/plant%2F1/weather/observed",
			query:  "before=1&date=2024-01-24",
			call: func(c *Client) (any, error) {
				return c.GetPlantWeatherObserved(ctx, "plant/1", "2024-01-24", map[string]string{"before": "1"}, nil)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMethod string
			var gotPath string
			var gotQuery string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.EscapedPath()
				gotQuery = r.URL.RawQuery
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			}))
			defer srv.Close()

			client := NewClient(srv.URL)
			if _, err := tt.call(client); err != nil {
				t.Fatalf("%s returned error: %v", tt.name, err)
			}
			if gotMethod != tt.method {
				t.Fatalf("unexpected method: got %s want %s", gotMethod, tt.method)
			}
			if gotPath != tt.path {
				t.Fatalf("unexpected path: got %s want %s", gotPath, tt.path)
			}
			if gotQuery != tt.query {
				t.Fatalf("unexpected query: got %s want %s", gotQuery, tt.query)
			}
		})
	}
}

func TestStartOAuthLoginReturnsRedirectLocation(t *testing.T) {
	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer target.Close()

	var gotPath string
	var gotQuery string
	redirectSource := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.Header().Set("Location", target.URL+"/oauth")
		w.WriteHeader(http.StatusFound)
	}))
	defer redirectSource.Close()

	client := NewClient(redirectSource.URL)
	out, err := client.StartOAuthLogin(context.Background(), "google", "app://cb", nil)
	if err != nil {
		t.Fatalf("StartOAuthLogin returned error: %v", err)
	}
	if gotPath != "/api/v3/account/login-with-oauth2" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotQuery != "provider=google&redirect_url=app%3A%2F%2Fcb" {
		t.Fatalf("unexpected query: %s", gotQuery)
	}
	if out.Location != target.URL+"/oauth" {
		t.Fatalf("unexpected redirect location: %s", out.Location)
	}
	if targetHits != 0 {
		t.Fatalf("expected redirect target not to be called, hits=%d", targetHits)
	}
}

func TestListOAuthMethodsOmitsAuthDefaults(t *testing.T) {
	var gotAuth string
	var gotAccountType string
	var gotCustom string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAccountType = r.Header.Get("Account-Type")
		gotCustom = r.Header.Get("X-Custom")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	client.SetAccessToken("token-value")
	client.SetAccountType(AccountTypeManager)
	client.SetDefaultHeader("X-Custom", "yes")

	_, err := client.ListOAuthMethods(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("ListOAuthMethods returned error: %v", err)
	}
	if gotAuth != "" {
		t.Fatalf("unexpected Authorization header: %s", gotAuth)
	}
	if gotAccountType != "" {
		t.Fatalf("unexpected Account-Type header: %s", gotAccountType)
	}
	if gotCustom != "yes" {
		t.Fatalf("unexpected custom header: %s", gotCustom)
	}
}

func TestStartOAuthLoginOmitsAuthDefaults(t *testing.T) {
	var gotAuth string
	var gotAccountType string
	var gotCustom string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAccountType = r.Header.Get("Account-Type")
		gotCustom = r.Header.Get("X-Custom")
		w.Header().Set("Location", "https://example.com/oauth")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	client.SetAccessToken("token-value")
	client.SetAccountType(AccountTypeManager)
	client.SetDefaultHeader("X-Custom", "yes")

	_, err := client.StartOAuthLogin(context.Background(), "google", "", nil)
	if err != nil {
		t.Fatalf("StartOAuthLogin returned error: %v", err)
	}
	if gotAuth != "" {
		t.Fatalf("unexpected Authorization header: %s", gotAuth)
	}
	if gotAccountType != "" {
		t.Fatalf("unexpected Account-Type header: %s", gotAccountType)
	}
	if gotCustom != "yes" {
		t.Fatalf("unexpected custom header: %s", gotCustom)
	}
}

func TestAuthenticateUserOmitsAuthDefaults(t *testing.T) {
	var gotAuth string
	var gotAccountType string
	var gotCustom string
	var gotMethod string
	var gotPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAccountType = r.Header.Get("Account-Type")
		gotCustom = r.Header.Get("X-Custom")
		gotMethod = r.Method
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	client.SetAccessToken("token-value")
	client.SetAccountType(AccountTypeManager)
	client.SetDefaultHeader("X-Custom", "yes")

	_, err := client.AuthenticateUser(context.Background(), map[string]any{
		"type":     "manager",
		"email":    "manager@example.com",
		"password": "pw",
	})
	if err != nil {
		t.Fatalf("AuthenticateUser returned error: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("unexpected method: %s", gotMethod)
	}
	if gotPath != "/api/v3/account/auth-with-password" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotAuth != "" {
		t.Fatalf("unexpected Authorization header: %s", gotAuth)
	}
	if gotAccountType != "" {
		t.Fatalf("unexpected Account-Type header: %s", gotAccountType)
	}
	if gotCustom != "yes" {
		t.Fatalf("unexpected custom header: %s", gotCustom)
	}
}

func TestRequestOptionsAcceptHeaderOverridesDefault(t *testing.T) {
	var (
		mu        sync.Mutex
		gotAccept string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAccept = r.Header.Get("Accept")
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	opts := &RequestOptions{
		Headers: map[string]string{
			"Accept": "text/plain",
		},
	}
	_, err := client.GetPlantList(context.Background(), nil, opts)
	if err != nil {
		t.Fatalf("GetPlantList returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotAccept != "text/plain" {
		t.Fatalf("unexpected Accept header: %s", gotAccept)
	}
}

func TestRequestOptionsLowercaseAcceptHeaderOverridesDefaultDeterministically(t *testing.T) {
	var (
		mu      sync.Mutex
		accepts []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		accepts = append(accepts, r.Header.Get("Accept"))
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	opts := &RequestOptions{
		Headers: map[string]string{
			"accept": "text/plain",
		},
	}

	for i := 0; i < 20; i++ {
		_, err := client.GetPlantList(context.Background(), nil, opts)
		if err != nil {
			t.Fatalf("GetPlantList returned error: %v", err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	for _, got := range accepts {
		if got != "text/plain" {
			t.Fatalf("unexpected Accept header: %s", got)
		}
	}
}

func TestDefaultHeadersDuplicateCaseDeterministic(t *testing.T) {
	var (
		mu      sync.Mutex
		accepts []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		accepts = append(accepts, r.Header.Get("Accept"))
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	client.SetDefaultHeaders(map[string]string{
		"Accept": "from-upper",
		"accept": "from-lower",
	})

	for i := 0; i < 20; i++ {
		_, err := client.GetPlantList(context.Background(), nil, nil)
		if err != nil {
			t.Fatalf("GetPlantList returned error: %v", err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	for _, got := range accepts {
		if got != "from-lower" {
			t.Fatalf("unexpected Accept header: %s", got)
		}
	}
}

func TestGetPlantListBlocksInsecureAuthorizationOnNonLoopback(t *testing.T) {
	client := NewClient("http://example.com")
	client.SetAccessToken("token-value")

	_, err := client.GetPlantList(context.Background(), nil, nil)
	if err == nil {
		t.Fatal("expected insecure transport error, got nil")
	}
	if !strings.Contains(err.Error(), "refusing to send request over insecure transport") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestAuthenticateUserBlocksInsecureHTTPWithoutAuthorizationHeader(t *testing.T) {
	client := NewClient("http://example.com")

	_, err := client.AuthenticateUser(context.Background(), map[string]any{
		"type":     "manager",
		"email":    "manager@example.com",
		"password": "pw",
	})
	if err == nil {
		t.Fatal("expected insecure transport error, got nil")
	}
	if !strings.Contains(err.Error(), "refusing to send request over insecure transport") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestAuthenticatedRequestsDoNotFollowRedirects(t *testing.T) {
	var (
		targetHits int
		targetAuth string
	)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		targetAuth = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer target.Close()

	redirectSource := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/from-redirect", http.StatusFound)
	}))
	defer redirectSource.Close()

	client := NewClient(redirectSource.URL)
	client.HTTPClient = redirectSource.Client()
	client.SetAccessToken("token-value")

	_, err := client.GetPlantList(context.Background(), nil, nil)
	if err == nil {
		t.Fatal("expected redirect response error, got nil")
	}
	patchErr, ok := err.(*PatchClientError)
	if !ok {
		t.Fatalf("expected PatchClientError, got %T (%v)", err, err)
	}
	if patchErr.StatusCode != http.StatusFound {
		t.Fatalf("unexpected status code: %d", patchErr.StatusCode)
	}
	if targetHits != 0 {
		t.Fatalf("expected redirect target not to be called, hits=%d auth=%q", targetHits, targetAuth)
	}
}

func TestBodyBearingRequestsDoNotFollowRedirects(t *testing.T) {
	var (
		targetHits int
	)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer target.Close()

	redirectSource := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/from-redirect", http.StatusTemporaryRedirect)
	}))
	defer redirectSource.Close()

	client := NewClient(redirectSource.URL)
	client.HTTPClient = redirectSource.Client()

	_, err := client.AuthenticateUser(context.Background(), map[string]any{
		"type":     "manager",
		"email":    "manager@example.com",
		"password": "pw",
	})
	if err == nil {
		t.Fatal("expected redirect response error, got nil")
	}
	patchErr, ok := err.(*PatchClientError)
	if !ok {
		t.Fatalf("expected PatchClientError, got %T (%v)", err, err)
	}
	if patchErr.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("unexpected status code: %d", patchErr.StatusCode)
	}
	if targetHits != 0 {
		t.Fatalf("expected redirect target not to be called, hits=%d", targetHits)
	}
}

func TestUnauthenticatedRequestsBlockHTTPSDowngradeRedirect(t *testing.T) {
	redirectSource := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/from-redirect", http.StatusFound)
	}))
	defer redirectSource.Close()

	client := NewClient(redirectSource.URL)
	client.HTTPClient = redirectSource.Client()

	_, err := client.GetPlantList(context.Background(), nil, nil)
	if err == nil {
		t.Fatal("expected insecure transport redirect error, got nil")
	}
	if !strings.Contains(err.Error(), "refusing to send request over insecure transport") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestAsBearerAcceptsLowercasePrefix(t *testing.T) {
	got := asBearer("bearer token-value")
	if got != "bearer token-value" {
		t.Fatalf("unexpected bearer token: %q", got)
	}
}

func TestPatchClientErrorOmitsBodyInErrorString(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("invalid request payload"))
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	_, err := client.GetPlantList(context.Background(), nil, nil)
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	if strings.Contains(err.Error(), "invalid request payload") {
		t.Fatalf("error message unexpectedly includes response body: %v", err)
	}
}

func TestPatchClientErrorBodySnippetTruncatesByRune(t *testing.T) {
	err := &PatchClientError{Body: "가나다라마바사아자차카타파하"}
	got := err.BodySnippet(5)
	want := "가나다라마..."
	if got != want {
		t.Fatalf("unexpected snippet: got %q want %q", got, want)
	}
}

func TestFieldworkCommandRequiresValidIdempotencyKeyBeforeNetwork(t *testing.T) {
	client := NewClient("https://example.invalid")
	_, err := client.FieldworkWorkCreate(context.Background(), map[string]any{}, nil)
	if err == nil || !strings.Contains(err.Error(), "Idempotency-Key") {
		t.Fatalf("expected idempotency validation error, got %v", err)
	}
}

func TestRefreshUserTokenRequiresAccountType(t *testing.T) {
	client := NewClient("https://example.invalid")
	client.SetAccessToken("token")
	_, err := client.RefreshUserToken(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "Account-Type") {
		t.Fatalf("expected Account-Type validation error, got %v", err)
	}
}

func TestFieldworkCommandUsesPathEncodingAndOmitsDefaultAccountType(t *testing.T) {
	var path, key, accountType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, key, accountType = r.RequestURI, r.Header.Get("Idempotency-Key"), r.Header.Get("Account-Type")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	client.SetAccessToken("participant-token")
	client.SetAccountType(AccountTypeManager)
	_, err := client.FieldworkWorkUpdate(context.Background(), "work/a", map[string]any{"name": "x"}, &RequestOptions{OmitAccountType: true, Headers: map[string]string{"Idempotency-Key": "command-01"}})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/api/v3/fieldwork/works/work%2Fa/update" || key != "command-01" || accountType != "" {
		t.Fatalf("path=%q key=%q account-type=%q", path, key, accountType)
	}
}

func TestFieldworkCommandUsesConfiguredAccountType(t *testing.T) {
	var accountType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accountType = r.Header.Get("Account-Type")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	client.SetAccountType(AccountTypeManager)
	_, err := client.FieldworkWorkCreate(context.Background(), map[string]any{}, &RequestOptions{Headers: map[string]string{"Idempotency-Key": "command-01"}})
	if err != nil {
		t.Fatal(err)
	}
	if accountType != "manager" {
		t.Fatalf("account-type=%q", accountType)
	}
}

func TestFileUploadUsesMultipartAndCommandKey(t *testing.T) {
	var file string
	var method, path, commandKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, commandKey = r.Method, r.URL.Path, r.Header.Get("Idempotency-Key")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		data, _ := io.ReadAll(f)
		file = string(data)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	_, err := client.FileUpload(context.Background(), "command-01", "note.txt", bytes.NewBufferString("body"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPost || path != "/api/v3/files" || commandKey != "command-01" || file != "body" {
		t.Fatalf("method=%s path=%s key=%s file=%q", method, path, commandKey, file)
	}
}

func TestFileUploadReplacesCaseVariantIdempotencyHeader(t *testing.T) {
	var commandKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		commandKey = r.Header.Get("Idempotency-Key")
		_, _ = io.Copy(io.Discard, r.Body)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	_, err := client.FileUpload(
		context.Background(),
		"fresh-key-123",
		"note.txt",
		bytes.NewBufferString("body"),
		&RequestOptions{Headers: map[string]string{"idempotency-key": "stale-key-456"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if commandKey != "fresh-key-123" {
		t.Fatalf("expected fresh command key, got %q", commandKey)
	}
}

func TestRequiredFieldworkBodiesRejectNilPayload(t *testing.T) {
	client := NewClient("https://example.invalid")
	calls := []struct {
		name string
		call func() error
	}{
		{"participant profile", func() error {
			_, err := client.FieldworkParticipantProfileUpdate(context.Background(), "work-1", nil, nil)
			return err
		}},
		{"temporary dispatch", func() error {
			_, err := client.FieldworkTemporaryPushDispatch(context.Background(), nil, nil)
			return err
		}},
		{"report edit", func() error {
			_, err := client.FieldworkWorkReportEdit(context.Background(), "work-1", nil, nil)
			return err
		}},
		{"member decline", func() error {
			_, err := client.FieldworkMemberDecline(context.Background(), "work-1", nil, nil)
			return err
		}},
	}
	for _, tc := range calls {
		if err := tc.call(); err == nil || !strings.Contains(err.Error(), "body") {
			t.Fatalf("%s: expected required-body error, got %v", tc.name, err)
		}
	}
	if _, err := client.SignupSafetyManager(context.Background(), nil, nil); err == nil || !strings.Contains(err.Error(), "body") {
		t.Fatalf("signup: expected required-body error, got %v", err)
	}
	if _, err := client.RegisterAssetToPlantGuarded(context.Background(), "plant-1", nil, nil); err == nil || !strings.Contains(err.Error(), "body") {
		t.Fatalf("guarded registration: expected required-body error, got %v", err)
	}
}

func TestFieldworkEventsStreamsUnreadWithoutOtherScope(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "watch=unread" {
			t.Errorf("query=%q", r.URL.RawQuery)
		}
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("accept=%q", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: one\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(started)
		<-release
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	body, err := client.FieldworkEvents(context.Background(), map[string]string{"watch": "unread"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	<-started
	buf := make([]byte, len("data: one\n\n"))
	if _, err := io.ReadFull(body, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "data: one\n\n" {
		t.Fatalf("stream=%q", buf)
	}
	close(release)
	if _, err := client.FieldworkEvents(context.Background(), map[string]string{"watch": "unread", "work_id": "w"}, nil); err == nil {
		t.Fatal("expected unread scope validation")
	}
}

func TestFieldworkAttachmentBytesHonorSecurity(t *testing.T) {
	var downloadAuth, contentAuth, contentAccountType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/fieldwork/attachments/download" {
			downloadAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
		} else {
			contentAuth, contentAccountType = r.Header.Get("Authorization"), r.Header.Get("Account-Type")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"looks":"json"}`))
			return
		}
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	client.SetAccessToken("token")
	client.SetAccountType(AccountTypeManager)
	download, err := client.FieldworkAttachmentDownload(context.Background(), "w", "key", "1", "sig", nil)
	if err != nil {
		t.Fatal(err)
	}
	content, err := client.FieldworkAttachmentContent(context.Background(), "w", "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(download) != 0 || string(content) != `{"looks":"json"}` || downloadAuth != "" || contentAuth != "Bearer token" || contentAccountType != "manager" {
		t.Fatalf("download=%v content=%v download-auth=%q content-auth=%q account-type=%q", download, content, downloadAuth, contentAuth, contentAccountType)
	}
}

func TestFieldworkReceiptRequiresOperationAndCommandKeyBeforeNetwork(t *testing.T) {
	client := NewClient("https://example.invalid")
	_, err := client.FieldworkReceiptGet(context.Background(), "", "short", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "command_key") {
		t.Fatalf("expected receipt validation error, got %v", err)
	}
}

func TestFieldworkAttachmentDownloadRequiresSignedQueryBeforeNetwork(t *testing.T) {
	_, err := NewClient("https://example.invalid").FieldworkAttachmentDownload(context.Background(), "w", "key", "", "sig", nil)
	if err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("expected download query validation error, got %v", err)
	}
}

func TestFieldworkMutationsAndUploadsCannotReplayBodies(t *testing.T) {
	client := NewClient("https://example.invalid")
	client.HTTPClient = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.GetBody != nil {
			t.Fatal("GetBody must be nil")
		}
		_, _ = io.Copy(io.Discard, req.Body)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
	})}
	opts := &RequestOptions{Headers: map[string]string{"Idempotency-Key": "command-01"}}
	if _, err := client.FieldworkWorkCreate(context.Background(), map[string]any{}, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := client.UploadPlantFiles(context.Background(), "p", "name", "file.txt", strings.NewReader("body"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := client.UploadPlantFiles(context.Background(), "p", "name", "bad\r\nfile.txt", strings.NewReader("body"), nil); err == nil {
		t.Fatal("expected unsafe filename error")
	}
	if _, err := client.FieldworkWorkCreate(context.Background(), nil, opts); err == nil {
		t.Fatal("expected missing command body error")
	}
}

func TestMultipartCancellationDoesNotWaitForBlockedReader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()
	reader := &blockedReader{started: make(chan struct{}), release: make(chan struct{})}
	defer close(reader.release)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := NewClient(srv.URL).UploadPlantFiles(ctx, "p", "name", "file.txt", reader, nil)
		done <- err
	}()
	<-reader.started
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancellation error")
		}
	case <-time.After(time.Second):
		t.Fatal("multipart upload waited for caller-owned blocked reader")
	}
}

func TestFieldworkEventsRejectsNonSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL).FieldworkEvents(context.Background(), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "text/event-stream") {
		t.Fatalf("expected SSE media type error, got %v", err)
	}
}

func TestFieldworkEventsCancelsStalledErrorBody(t *testing.T) {
	client := NewClient("https://example.invalid")
	client.HTTPClient = &http.Client{Timeout: 20 * time.Millisecond, Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusBadGateway, Header: make(http.Header), Body: contextBody{ctx: req.Context()}, Request: req}, nil
	})}
	started := time.Now()
	_, err := client.FieldworkEvents(context.Background(), nil, nil)
	if err == nil || time.Since(started) > time.Second {
		t.Fatalf("stalled error body was not cancelled: %v", err)
	}
}

func TestBuildURLRejectsDecodedDotSegments(t *testing.T) {
	client := NewClient("https://example.invalid")
	for _, path := range []string{"/api/v3/plants/.", "/api/v3/plants/%2E%2E"} {
		if _, err := client.buildURL(path, nil); err == nil {
			t.Fatalf("expected dot segment rejection for %q", path)
		}
	}
}

func TestFieldworkCommandDoesNotRetryAfterReusedConnectionCloses(t *testing.T) {
	var commandCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/plants" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		commandCount.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	client.HTTPClient = srv.Client()
	if _, err := client.GetPlantList(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	_, err := client.FieldworkWorkCreate(context.Background(), map[string]any{}, &RequestOptions{Headers: map[string]string{"Idempotency-Key": "command-01"}})
	if err == nil {
		t.Fatal("expected connection-close error")
	}
	if commandCount.Load() != 1 {
		t.Fatalf("command deliveries=%d", commandCount.Load())
	}
}
