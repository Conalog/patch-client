package patchclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type AccountType string

const (
	AccountTypeViewer    AccountType = "viewer"
	AccountTypeManager   AccountType = "manager"
	AccountTypeTemporary AccountType = "temporary"
)

type RequestOptions struct {
	AccessToken     string
	AccountType     AccountType
	OmitAccountType bool
	Headers         map[string]string
}

type Client struct {
	BaseURL    string
	HTTPClient *http.Client
	mu         sync.RWMutex

	AccessToken string
	AccountType AccountType

	defaultHeaders    map[string]string
	maxResponseBytes  int64
	allowInsecureHTTP bool
}

type PatchClientError struct {
	Method     string
	URL        string
	StatusCode int
	Body       string
}

type OAuthLoginRedirect struct {
	Location string
}

type HeadResponse struct {
	StatusCode    int
	ContentLength int64
	ContentRange  string
	AcceptRanges  string
	ETag          string
}

type BlueprintV4Response struct {
	StatusCode int
	ETag       string
	Body       any
}

const defaultMaxResponseBytes int64 = 10 << 20
const maxFileUploadChunkBytes = 8 << 20
const maxInt64 = int64(^uint64(0) >> 1)

var fallbackHTTPClient = &http.Client{Timeout: 30 * time.Second}

func (e *PatchClientError) Error() string {
	if e.Method != "" && e.URL != "" {
		return fmt.Sprintf("PATCH API request failed: %s %s returned status %d", e.Method, e.URL, e.StatusCode)
	}
	return fmt.Sprintf("PATCH API request failed with status %d", e.StatusCode)
}

func (e *PatchClientError) BodySnippet(maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}

	body := strings.TrimSpace(e.Body)
	runes := []rune(body)
	if len(runes) <= maxRunes {
		return body
	}
	return string(runes[:maxRunes]) + "..."
}

func NewClient(baseURL string) *Client {
	if baseURL == "" {
		baseURL = "https://patch-api.conalog.com"
	}
	baseURL = normalizeBaseURL(baseURL)
	return &Client{
		BaseURL:          strings.TrimRight(baseURL, "/"),
		HTTPClient:       &http.Client{Timeout: 30 * time.Second},
		defaultHeaders:   map[string]string{},
		maxResponseBytes: defaultMaxResponseBytes,
	}
}

func (c *Client) SetAccessToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.AccessToken = token
}

func (c *Client) SetAccountType(accountType AccountType) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.AccountType = accountType
}

func (c *Client) SetDefaultHeader(key string, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.defaultHeaders == nil {
		c.defaultHeaders = map[string]string{}
	}
	c.defaultHeaders[key] = value
}

func (c *Client) SetDefaultHeaders(headers map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.defaultHeaders = cloneMap(headers)
}

func (c *Client) GetDefaultHeaders() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return cloneMap(c.defaultHeaders)
}

func (c *Client) SetMaxResponseBytes(limit int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if limit <= 0 {
		c.maxResponseBytes = defaultMaxResponseBytes
		return
	}
	c.maxResponseBytes = limit
}

func (c *Client) SetAllowInsecureHTTP(allow bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.allowInsecureHTTP = allow
}

func (c *Client) AuthenticateUser(ctx context.Context, payload any) (any, error) {
	return c.doJSONNoAuth(ctx, http.MethodPost, "/api/v3/account/auth-with-password", nil, payload, nil)
}

func (c *Client) RefreshUserToken(ctx context.Context, opts *RequestOptions) (any, error) {
	return c.RefreshUserTokenWithBody(ctx, nil, opts)
}

func (c *Client) RefreshUserTokenWithBody(ctx context.Context, payload any, opts *RequestOptions) (any, error) {
	headers := c.mergeHeaders(opts)
	if (opts != nil && opts.OmitAccountType) || headers["Account-Type"] == "" {
		return nil, fmt.Errorf("refresh-token requires Account-Type")
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v3/account/refresh-token", nil, payload, opts)
}

func (c *Client) GetAccountInfo(ctx context.Context, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, "/api/v3/account/", nil, nil, opts)
}

func (c *Client) GetAccountInfoWithDeviceAccess(ctx context.Context, deviceAccess string, opts *RequestOptions) (any, error) {
	if deviceAccess != "" && deviceAccess != "write" && deviceAccess != "unlink" {
		return nil, fmt.Errorf("device_access must be 'write' or 'unlink'")
	}
	return c.doJSON(ctx, http.MethodGet, "/api/v3/account/", map[string]string{"device_access": deviceAccess}, nil, opts)
}

func (c *Client) SignupSafetyManager(ctx context.Context, payload any, opts *RequestOptions) (any, error) {
	if payload == nil {
		return nil, fmt.Errorf("request body is required")
	}
	return c.doJSONNoAuth(ctx, http.MethodPost, "/api/v3/account/safety-manager/signup", nil, payload, opts)
}

func (c *Client) ListOAuthMethods(ctx context.Context, query map[string]string, opts *RequestOptions) (any, error) {
	return c.doJSONNoAuth(ctx, http.MethodGet, "/api/v3/account/auth-methods", query, nil, opts)
}

func (c *Client) StartOAuthLogin(ctx context.Context, provider string, redirectURL string, opts *RequestOptions) (*OAuthLoginRedirect, error) {
	query := map[string]string{"provider": provider}
	if redirectURL != "" {
		query["redirect_url"] = redirectURL
	}
	return c.doRedirectNoAuth(ctx, "/api/v3/account/login-with-oauth2", query, opts)
}

func (c *Client) ListCombinerModelInfo(ctx context.Context, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, "/api/v3/model-info/combiners", nil, nil, opts)
}

func (c *Client) ListInverterModelInfo(ctx context.Context, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, "/api/v3/model-info/inverters", nil, nil, opts)
}

func (c *Client) ListModuleModelInfo(ctx context.Context, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, "/api/v3/model-info/modules", nil, nil, opts)
}

func (c *Client) CreateOrganizationMember(ctx context.Context, organizationID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/orgs/%s/members", encodePath(organizationID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) AssignPlantPermission(ctx context.Context, organizationID string, plantID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/orgs/%s/plants/%s/permissions/grant", encodePath(organizationID), encodePath(plantID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) RemovePlantPermission(ctx context.Context, organizationID string, plantID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/orgs/%s/plants/%s/permissions/revoke", encodePath(organizationID), encodePath(plantID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) CreateChildOrg(ctx context.Context, organizationID string, payload any, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v3/orgs/%s/children", encodePath(organizationID)), nil, payload, opts)
}

func (c *Client) MovePlantOrganization(ctx context.Context, organizationID, plantID string, payload any, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v3/orgs/%s/plants/%s/move", encodePath(organizationID), encodePath(plantID)), nil, payload, opts)
}

func (c *Client) TransferOrgOwnership(ctx context.Context, organizationID, memberID string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v3/orgs/%s/members/%s/transfer-ownership", encodePath(organizationID), encodePath(memberID)), nil, nil, opts)
}

func (c *Client) GetPlantList(ctx context.Context, query map[string]string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, "/api/v3/plants", query, nil, opts)
}

func (c *Client) CreatePlant(ctx context.Context, payload any, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodPost, "/api/v3/plants", nil, payload, opts)
}

func (c *Client) GetPlantDetails(ctx context.Context, plantID string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, nil, nil, opts)
}

func (c *Client) GetPlantBlueprint(ctx context.Context, plantID string, date string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/blueprint", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, map[string]string{"date": date}, nil, opts)
}

func (c *Client) ListPlantBlueprints(ctx context.Context, plantID string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/blueprints", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, nil, nil, opts)
}

func (c *Client) RecordPlantBlueprint(ctx context.Context, plantID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/blueprints/record", encodePath(plantID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) GetPlantBlueprintData(ctx context.Context, plantID string, blueprintID string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/blueprints/%s", encodePath(plantID), encodePath(blueprintID))
	return c.doJSON(ctx, http.MethodGet, path, nil, nil, opts)
}

func (c *Client) ListPlantComments(ctx context.Context, plantID string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/comments", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, nil, nil, opts)
}

func (c *Client) GetPlantComment(ctx context.Context, plantID, commentID string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/plants/%s/comments/%s", encodePath(plantID), encodePath(commentID)), nil, nil, opts)
}

func (c *Client) ListPlantMemos(ctx context.Context, plantID string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/plants/%s/memos", encodePath(plantID)), nil, nil, opts)
}
func (c *Client) GetPlantMemo(ctx context.Context, plantID, commentID string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/plants/%s/memos/%s", encodePath(plantID), encodePath(commentID)), nil, nil, opts)
}
func (c *Client) StartPlantMemoThread(ctx context.Context, plantID string, payload any, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v3/plants/%s/memos/start_thread", encodePath(plantID)), nil, payload, opts)
}
func (c *Client) EditPlantMemo(ctx context.Context, plantID, commentID string, payload any, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v3/plants/%s/memos/%s/edit", encodePath(plantID), encodePath(commentID)), nil, payload, opts)
}
func (c *Client) ReplyPlantMemo(ctx context.Context, plantID, commentID string, payload any, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v3/plants/%s/memos/%s/reply", encodePath(plantID), encodePath(commentID)), nil, payload, opts)
}
func (c *Client) ChangePlantMemoState(ctx context.Context, plantID, commentID string, payload any, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v3/plants/%s/memos/%s/state", encodePath(plantID), encodePath(commentID)), nil, payload, opts)
}

func (c *Client) StartPlantCommentThread(ctx context.Context, plantID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/comments/start_thread", encodePath(plantID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) EditPlantComment(ctx context.Context, plantID string, commentID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/comments/%s/edit", encodePath(plantID), encodePath(commentID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) ReplyPlantComment(ctx context.Context, plantID string, commentID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/comments/%s/reply", encodePath(plantID), encodePath(commentID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) ChangePlantCommentState(ctx context.Context, plantID string, commentID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/comments/%s/state", encodePath(plantID), encodePath(commentID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) ListPlantFilters(ctx context.Context, plantID string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/filters", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, nil, nil, opts)
}

func (c *Client) CreatePlantFilter(ctx context.Context, plantID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/filters/create", encodePath(plantID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) DeletePlantFilter(ctx context.Context, plantID string, filterID string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/filters/%s", encodePath(plantID), encodePath(filterID))
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil, opts)
}

func (c *Client) RenamePlantFilter(ctx context.Context, plantID string, filterID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/filters/%s/rename", encodePath(plantID), encodePath(filterID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) GetPlantAnomalyTimeline(ctx context.Context, plantID string, date string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/indicator/anomaly", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, map[string]string{"date": date}, nil, opts)
}

func (c *Client) GetPlantAnomalyLogs(ctx context.Context, plantID string, date string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/indicator/anomaly/logs", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, queryWithDate(query, date), nil, opts)
}

func (c *Client) FilterPlantAnomalyLogs(ctx context.Context, plantID string, date string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/indicator/anomaly/logs/filter", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, queryWithDate(query, date), nil, opts)
}

func (c *Client) GetPlantAnomalySnapshots(ctx context.Context, plantID string, date string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/indicator/anomaly/snapshots", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, queryWithDate(query, date), nil, opts)
}

func (c *Client) GetDeviceState(ctx context.Context, plantID string, date string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/indicator/device-state", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, queryWithDate(query, date), nil, opts)
}

func (c *Client) GetAssetHealthLevel(ctx context.Context, plantID string, unit string, date string, view string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/indicator/health-level/%s", encodePath(plantID), encodePath(unit))
	query := map[string]string{"date": date}
	if view != "" {
		query["view"] = view
	}
	return c.doJSON(ctx, http.MethodGet, path, query, nil, opts)
}

func (c *Client) ListInverterLogs(ctx context.Context, plantID string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/logs/inverter", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, query, nil, opts)
}

func (c *Client) ListDeviceTransitionLogs(ctx context.Context, plantID string, query map[string]string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/plants/%s/logs/device", encodePath(plantID)), query, nil, opts)
}
func (c *Client) ListESSTransitionLogs(ctx context.Context, plantID string, query map[string]string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/plants/%s/logs/ess", encodePath(plantID)), query, nil, opts)
}

func (c *Client) ListInverterLogsByID(ctx context.Context, plantID string, inverterID string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/logs/inverters/%s", encodePath(plantID), encodePath(inverterID))
	return c.doJSON(ctx, http.MethodGet, path, query, nil, opts)
}

func (c *Client) GetLatestDeviceMetrics(ctx context.Context, plantID string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/metrics/device/latest", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, query, nil, opts)
}

func (c *Client) GetLatestInverterMetrics(ctx context.Context, plantID string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/metrics/inverter/latest", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, nil, nil, opts)
}

func (c *Client) GetLatestEdgeMetrics(ctx context.Context, plantID string, query map[string]string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/plants/%s/metrics/edge/latest", encodePath(plantID)), query, nil, opts)
}

func (c *Client) UploadPlantFiles(ctx context.Context, plantID, name, filename string, file io.Reader, opts *RequestOptions) (any, error) {
	return c.doMultipart(ctx, fmt.Sprintf("/api/v3/plants/%s/files", encodePath(plantID)), map[string]string{"name": name}, "filename", filename, file, opts, false)
}
func (c *Client) UploadPlantImages(ctx context.Context, plantID, name, filename string, file io.Reader, opts *RequestOptions) (any, error) {
	return c.doMultipart(ctx, fmt.Sprintf("/api/v3/plants/%s/images", encodePath(plantID)), map[string]string{"name": name}, "filename", filename, file, opts, false)
}

func (c *Client) GetMetricsByDate(
	ctx context.Context,
	plantID string,
	source string,
	unit string,
	interval string,
	date string,
	query map[string]string,
	opts *RequestOptions,
) (any, error) {
	path := fmt.Sprintf(
		"/api/v3/plants/%s/metrics/%s/%s-%s",
		encodePath(plantID),
		encodePath(source),
		encodePath(unit),
		encodePath(interval),
	)
	q := cloneMap(query)
	q["date"] = date
	return c.doJSON(ctx, http.MethodGet, path, q, nil, opts)
}

func (c *Client) GetPlantRegistryTimeline(ctx context.Context, plantID string, date string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/registry", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, map[string]string{"date": date}, nil, opts)
}

func (c *Client) GetPlantRegistryLogs(ctx context.Context, plantID string, date string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/registry/logs", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, queryWithDate(query, date), nil, opts)
}

func (c *Client) FilterPlantRegistryLogs(ctx context.Context, plantID string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/registry/logs/filter", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, query, nil, opts)
}

func (c *Client) RegisterAssetToPlant(ctx context.Context, plantID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/registry/register", encodePath(plantID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) RegisterAssetToPlantGuarded(ctx context.Context, plantID string, payload any, opts *RequestOptions) (any, error) {
	if payload == nil {
		return nil, fmt.Errorf("request body is required")
	}
	path := fmt.Sprintf("/api/v3/plants/%s/registry/register-guarded", encodePath(plantID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) GetPlantRegistrySnapshots(ctx context.Context, plantID string, date string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/registry/snapshots", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, queryWithDate(query, date), nil, opts)
}

func (c *Client) GetPlantRegistryStat(ctx context.Context, plantID string, date string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/registry/stat", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, map[string]string{"date": date}, nil, opts)
}

func (c *Client) UnregisterAssetFromPlant(ctx context.Context, plantID string, payload any, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/registry/unregister", encodePath(plantID))
	return c.doJSON(ctx, http.MethodPost, path, nil, payload, opts)
}

func (c *Client) GetPlantWeatherForecast(ctx context.Context, plantID string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/weather/forecast", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, query, nil, opts)
}

func (c *Client) GetPlantWeatherObserved(ctx context.Context, plantID string, date string, query map[string]string, opts *RequestOptions) (any, error) {
	path := fmt.Sprintf("/api/v3/plants/%s/weather/observed", encodePath(plantID))
	return c.doJSON(ctx, http.MethodGet, path, queryWithDate(query, date), nil, opts)
}

func (c *Client) FileUpload(ctx context.Context, commandKey, filename string, file io.Reader, opts *RequestOptions) (any, error) {
	keyOpts, err := withCommandKey(opts, commandKey)
	if err != nil {
		return nil, err
	}
	return c.doMultipart(ctx, "/api/v3/files", nil, "file", filename, file, keyOpts, true)
}

func (c *Client) FileUploadStart(ctx context.Context, payload any, commandKey string, opts *RequestOptions) (any, error) {
	keyOpts, err := withCommandKey(opts, commandKey)
	if err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, fmt.Errorf("upload request body is required")
	}
	return c.doJSONFieldwork(ctx, http.MethodPost, "/api/v3/files/upload-sessions", nil, payload, keyOpts)
}

func (c *Client) FileUploadBytes(ctx context.Context, sessionID, uploadContext, uploadOffset string, data []byte, opts *RequestOptions) (any, error) {
	if sessionID == "" || uploadContext == "" || uploadOffset == "" {
		return nil, fmt.Errorf("session_id, Upload-Context, and Upload-Offset are required")
	}
	if len([]rune(uploadContext)) > 8192 {
		return nil, fmt.Errorf("Upload-Context must be at most 8192 characters")
	}
	offset, err := strconv.ParseInt(uploadOffset, 10, 64)
	if err != nil || offset < 0 {
		return nil, fmt.Errorf("Upload-Offset must be a non-negative integer")
	}
	if len(data) < 1 || len(data) > maxFileUploadChunkBytes {
		return nil, fmt.Errorf("upload byte chunk must contain 1 to %d bytes", maxFileUploadChunkBytes)
	}
	path := "/api/v3/files/upload-sessions/" + encodePath(sessionID) + "/bytes"
	return c.doJSON(ctx, http.MethodPatch, path, nil, rawBody{
		data:        data,
		contentType: "application/offset+octet-stream",
		headers: map[string]string{
			"Upload-Context": uploadContext,
			"Upload-Offset":  strconv.FormatInt(offset, 10),
		},
	}, opts)
}

func (c *Client) CreatePanelPhotoMission(ctx context.Context, plantID string, payload any, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodPost, "/api/v3/plants/"+encodePath(plantID)+"/drone-inspection/panel-missions", nil, payload, opts)
}

func (c *Client) GetPanelPhotoMission(ctx context.Context, plantID, missionID string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, "/api/v3/plants/"+encodePath(plantID)+"/drone-inspection/panel-missions/"+encodePath(missionID), nil, nil, opts)
}

func (c *Client) GetPanelPhotoResults(ctx context.Context, plantID, missionID string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, "/api/v3/plants/"+encodePath(plantID)+"/drone-inspection/panel-missions/"+encodePath(missionID)+"/photos", nil, nil, opts)
}

func (c *Client) GetLatestEquipMetrics(ctx context.Context, plantID string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, "/api/v3/plants/"+encodePath(plantID)+"/metrics/equip/latest", nil, nil, opts)
}

func (c *Client) GetPlantTasks(ctx context.Context, plantID string, opts *RequestOptions) (any, error) {
	return c.doJSON(ctx, http.MethodGet, "/api/v3/plants/"+encodePath(plantID)+"/tasks", nil, nil, opts)
}

func (c *Client) GetV4PlantBlueprint(ctx context.Context, plantID, date string, opts *RequestOptions) (*BlueprintV4Response, error) {
	if date == "" {
		return nil, fmt.Errorf("date is required")
	}
	path := fmt.Sprintf("/api/v4/plants/%s/blueprint", encodePath(plantID))
	target, err := c.buildURL(path, map[string]string{"date": date})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(nonNilContext(ctx), http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	headers := c.mergeHeaders(opts)
	if opts != nil && opts.OmitAccountType {
		delete(headers, "Account-Type")
	}
	if headers["Account-Type"] == "" {
		return nil, fmt.Errorf("Account-Type is required for v4 plant blueprint")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if c.shouldBlockInsecureRequest(target) {
		return nil, fmt.Errorf("refusing to send request over insecure transport")
	}
	resp, err := withRedirectsDisabled(c.httpClient()).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return &BlueprintV4Response{StatusCode: resp.StatusCode, ETag: resp.Header.Get("ETag")}, nil
	}
	payload, overflowed, err := readBodyWithLimit(resp.Body, c.responseLimit())
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &PatchClientError{Method: http.MethodGet, URL: target, StatusCode: resp.StatusCode, Body: string(payload)}
	}
	if overflowed {
		return nil, fmt.Errorf("response body exceeds %d bytes", c.responseLimit())
	}
	var body any
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &body); err != nil {
			return nil, err
		}
	}
	return &BlueprintV4Response{StatusCode: resp.StatusCode, ETag: resp.Header.Get("ETag"), Body: body}, nil
}

func (c *Client) doHEAD(ctx context.Context, path string, query map[string]string, opts *RequestOptions, authenticated bool) (*HeadResponse, error) {
	target, err := c.buildURL(path, query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(nonNilContext(ctx), http.MethodHead, target, nil)
	if err != nil {
		return nil, err
	}
	headers := c.mergeHeaders(opts)
	if opts != nil && opts.OmitAccountType {
		delete(headers, "Account-Type")
	}
	if !authenticated {
		suppressAuthHeaders(headers)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if c.shouldBlockInsecureRequest(target) {
		return nil, fmt.Errorf("refusing to send request over insecure transport")
	}
	resp, err := withRedirectsDisabled(c.httpClient()).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		payload, _, readErr := readBodyWithLimit(resp.Body, c.responseLimit())
		if readErr != nil {
			return nil, readErr
		}
		return nil, &PatchClientError{Method: http.MethodHead, URL: target, StatusCode: resp.StatusCode, Body: string(payload)}
	}
	return &HeadResponse{
		StatusCode:    resp.StatusCode,
		ContentLength: resp.ContentLength,
		ContentRange:  resp.Header.Get("Content-Range"),
		AcceptRanges:  resp.Header.Get("Accept-Ranges"),
		ETag:          resp.Header.Get("ETag"),
	}, nil
}

func withCommandKey(opts *RequestOptions, key string) (*RequestOptions, error) {
	if !idempotencyKeyPattern.MatchString(key) {
		return nil, fmt.Errorf("Idempotency-Key must match %s", idempotencyKeyPattern.String())
	}
	next := &RequestOptions{}
	if opts != nil {
		*next = *opts
		next.Headers = cloneMap(opts.Headers)
	}
	if next.Headers == nil {
		next.Headers = map[string]string{}
	}
	for k := range next.Headers {
		if strings.EqualFold(k, "Idempotency-Key") {
			delete(next.Headers, k)
		}
	}
	next.Headers["Idempotency-Key"] = key
	return next, nil
}

func (c *Client) doJSON(
	ctx context.Context,
	method string,
	path string,
	query map[string]string,
	jsonBody any,
	opts *RequestOptions,
) (any, error) {
	return c.doJSONWithAuth(ctx, method, path, query, jsonBody, opts, true, false, false)
}

func (c *Client) doJSONFieldwork(ctx context.Context, method, path string, query map[string]string, jsonBody any, opts *RequestOptions) (any, error) {
	return c.doJSONWithAuth(ctx, method, path, query, jsonBody, opts, true, true, false)
}

func (c *Client) doJSONNoAuth(
	ctx context.Context,
	method string,
	path string,
	query map[string]string,
	jsonBody any,
	opts *RequestOptions,
) (any, error) {
	return c.doJSONWithAuth(ctx, method, path, query, jsonBody, opts, false, false, false)
}

func (c *Client) doBytesWithAuth(ctx context.Context, method, path string, query map[string]string, opts *RequestOptions, sendAuth, fieldwork bool) ([]byte, error) {
	value, err := c.doJSONWithAuth(ctx, method, path, query, nil, opts, sendAuth, fieldwork, true)
	if err != nil {
		return nil, err
	}
	return value.([]byte), nil
}

func (c *Client) doJSONWithAuth(
	ctx context.Context,
	method string,
	path string,
	query map[string]string,
	jsonBody any,
	opts *RequestOptions,
	sendAuth bool,
	fieldwork bool,
	rawBytes bool,
) (any, error) {
	target, err := c.buildURL(path, query)
	if err != nil {
		return nil, err
	}

	var body io.Reader
	contentType := ""
	hasBody := false
	multipartUpload := false
	rawHeaders := map[string]string{}
	if multipart, ok := jsonBody.(multipartBody); ok {
		body = multipart.reader
		contentType = multipart.contentType
		hasBody = true
		multipartUpload = true
	} else if raw, ok := jsonBody.(rawBody); ok {
		body = bytes.NewReader(raw.data)
		contentType = raw.contentType
		hasBody = true
		rawHeaders = raw.headers
	} else if jsonBody != nil {
		encoded, marshalErr := json.Marshal(jsonBody)
		if marshalErr != nil {
			return nil, marshalErr
		}
		body = bytes.NewReader(encoded)
		contentType = "application/json"
		hasBody = true
	}

	req, err := http.NewRequestWithContext(nonNilContext(ctx), method, target, body)
	if err != nil {
		return nil, err
	}
	if hasBody && (fieldwork || multipartUpload || len(rawHeaders) > 0) {
		req.GetBody = nil
	}

	headers := c.mergeHeaders(opts)
	if opts != nil && opts.OmitAccountType {
		delete(headers, "Account-Type")
	}
	if !sendAuth {
		suppressAuthHeaders(headers)
	}
	if headers["Accept"] == "" {
		headers["Accept"] = "application/json"
	}
	if contentType != "" {
		headers["Content-Type"] = contentType
	}
	for k, v := range rawHeaders {
		headers[k] = v
	}

	for k, v := range headers {
		req.Header.Set(k, v)
	}

	if c.shouldBlockInsecureRequest(target) {
		return nil, fmt.Errorf("refusing to send request over insecure transport")
	}

	client := c.httpClient()
	if shouldDisableRedirects(headers, hasBody) {
		client = withRedirectsDisabled(client)
	} else {
		client = withRedirectSecurityChecks(client, c.shouldBlockInsecureRequest)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	limit := c.responseLimit()
	payload, overflowed, err := readBodyWithLimit(resp.Body, limit)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &PatchClientError{
			Method:     method,
			URL:        target,
			StatusCode: resp.StatusCode,
			Body:       string(payload),
		}
	}
	if overflowed {
		return nil, fmt.Errorf("response body exceeds %d bytes", limit)
	}
	if rawBytes {
		return payload, nil
	}

	if len(payload) == 0 {
		return nil, nil
	}

	if isJSONContentType(resp.Header.Get("Content-Type")) {
		var out any
		if err := json.Unmarshal(payload, &out); err != nil {
			return nil, err
		}
		return out, nil
	}

	return string(payload), nil
}

func (c *Client) doMultipart(ctx context.Context, path string, fields map[string]string, fileField, filename string, file io.Reader, opts *RequestOptions, fieldwork bool) (any, error) {
	if file == nil {
		return nil, fmt.Errorf("file is required")
	}
	if strings.ContainsAny(filename, "\r\n") {
		return nil, fmt.Errorf("filename cannot contain carriage return or newline")
	}
	reader, pipeWriter := io.Pipe()
	writer := multipart.NewWriter(pipeWriter)
	go func() {
		var err error
		for k, v := range fields {
			if err = writer.WriteField(k, v); err != nil {
				break
			}
		}
		if err == nil {
			var part io.Writer
			part, err = writer.CreateFormFile(fileField, filename)
			if err == nil {
				_, err = io.Copy(part, file)
			}
		}
		if closeErr := writer.Close(); err == nil {
			err = closeErr
		}
		_ = pipeWriter.CloseWithError(err)
	}()
	value, err := c.doJSONWithAuth(ctx, http.MethodPost, path, nil, multipartBody{reader, writer.FormDataContentType()}, opts, true, fieldwork, false)
	_ = reader.Close()
	return value, err
}

type multipartBody struct {
	reader      io.Reader
	contentType string
}

type rawBody struct {
	data        []byte
	contentType string
	headers     map[string]string
}

func (c *Client) doRedirectNoAuth(ctx context.Context, path string, query map[string]string, opts *RequestOptions) (*OAuthLoginRedirect, error) {
	target, err := c.buildURL(path, query)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(nonNilContext(ctx), http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	headers := c.mergeHeaders(opts)
	suppressAuthHeaders(headers)
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	if c.shouldBlockInsecureRequest(target) {
		return nil, fmt.Errorf("refusing to send request over insecure transport")
	}

	resp, err := withRedirectsDisabled(c.httpClient()).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusFound {
		return &OAuthLoginRedirect{Location: resp.Header.Get("Location")}, nil
	}

	payload, _, err := readBodyWithLimit(resp.Body, c.responseLimit())
	if err != nil {
		return nil, err
	}
	return nil, &PatchClientError{
		Method:     http.MethodGet,
		URL:        target,
		StatusCode: resp.StatusCode,
		Body:       string(payload),
	}
}

func (c *Client) buildURL(path string, query map[string]string) (string, error) {
	for _, segment := range strings.Split(path, "/") {
		decoded, err := url.PathUnescape(segment)
		if err != nil {
			return "", err
		}
		if decoded == "." || decoded == ".." {
			return "", fmt.Errorf("path cannot contain dot segments")
		}
	}
	target, err := url.Parse(strings.TrimRight(c.BaseURL, "/") + path)
	if err != nil {
		return "", err
	}

	params := target.Query()
	for k, v := range query {
		if v != "" {
			params.Set(k, v)
		}
	}
	target.RawQuery = params.Encode()
	return target.String(), nil
}

func (c *Client) mergeHeaders(opts *RequestOptions) map[string]string {
	c.mu.RLock()
	defaultHeaders := cloneMap(c.defaultHeaders)
	token := c.AccessToken
	accountType := c.AccountType
	c.mu.RUnlock()

	headers := map[string]string{}
	for _, k := range sortedHeaderKeys(defaultHeaders) {
		v := defaultHeaders[k]
		ck := canonicalHeaderKey(k)
		if ck != "" {
			headers[ck] = v
		}
	}

	if opts != nil && opts.AccessToken != "" {
		token = opts.AccessToken
	}
	if token != "" {
		headers["Authorization"] = asBearer(token)
	}

	if opts != nil && opts.AccountType != "" {
		accountType = opts.AccountType
	}
	if accountType != "" {
		headers["Account-Type"] = string(accountType)
	}

	if opts != nil {
		for _, k := range sortedHeaderKeys(opts.Headers) {
			v := opts.Headers[k]
			ck := canonicalHeaderKey(k)
			if ck != "" {
				headers[ck] = v
			}
		}
	}

	return headers
}

func suppressAuthHeaders(headers map[string]string) {
	delete(headers, "Authorization")
	delete(headers, "Account-Type")
}

func asBearer(token string) string {
	if len(token) >= len("Bearer ") && strings.EqualFold(token[:len("Bearer ")], "Bearer ") {
		return token
	}
	return "Bearer " + token
}

func encodePath(v string) string {
	return url.PathEscape(v)
}

func cloneMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func queryWithDate(query map[string]string, date string) map[string]string {
	q := cloneMap(query)
	q["date"] = date
	return q
}

func canonicalHeaderKey(k string) string {
	k = strings.TrimSpace(k)
	if k == "" {
		return ""
	}
	return textproto.CanonicalMIMEHeaderKey(k)
}

func sortedHeaderKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (c *Client) httpClient() *http.Client {
	c.mu.RLock()
	client := c.HTTPClient
	c.mu.RUnlock()
	if client == nil {
		return fallbackHTTPClient
	}
	return client
}

func (c *Client) responseLimit() int64 {
	c.mu.RLock()
	limit := c.maxResponseBytes
	c.mu.RUnlock()
	if limit <= 0 {
		return defaultMaxResponseBytes
	}
	return limit
}

func (c *Client) shouldBlockInsecureRequest(target string) bool {
	c.mu.RLock()
	allowInsecure := c.allowInsecureHTTP
	c.mu.RUnlock()
	if allowInsecure {
		return false
	}
	u, err := url.Parse(target)
	if err != nil {
		return true
	}
	if strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() == false
	}
	return !strings.EqualFold(host, "localhost")
}

func shouldDisableRedirects(headers map[string]string, hasBody bool) bool {
	// This policy is intentionally stricter than net/http defaults:
	// any non-empty header beyond Accept/Content-Type disables redirects.
	// The goal is to avoid replaying request context unexpectedly.
	if hasBody || hasAuthorizationHeader(headers) {
		return true
	}
	for k, v := range headers {
		if strings.TrimSpace(v) == "" {
			continue
		}
		if strings.EqualFold(k, "Accept") || strings.EqualFold(k, "Content-Type") {
			continue
		}
		return true
	}
	return false
}

func normalizeBaseURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimRight(raw, "/")
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return strings.TrimRight(parsed.String(), "/")
}

func hasAuthorizationHeader(headers map[string]string) bool {
	for k, v := range headers {
		if strings.EqualFold(k, "Authorization") && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

func withRedirectsDisabled(in *http.Client) *http.Client {
	out := *in
	out.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &out
}

func withStreamTimeoutDisabled(in *http.Client) *http.Client {
	out := *withRedirectsDisabled(in)
	if in.Timeout > 0 {
		var transport *http.Transport
		switch current := out.Transport.(type) {
		case nil:
			transport = http.DefaultTransport.(*http.Transport).Clone()
		case *http.Transport:
			transport = current.Clone()
		}
		if transport != nil {
			if transport.ResponseHeaderTimeout == 0 {
				transport.ResponseHeaderTimeout = in.Timeout
			}
			out.Transport = transport
		}
	}
	// SSE has no response end. The request context and transport still control cancellation and connection setup.
	out.Timeout = 0
	return &out
}

func withRedirectSecurityChecks(in *http.Client, shouldBlock func(string) bool) *http.Client {
	out := *in
	previous := in.CheckRedirect
	out.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		// Match net/http default redirect ceiling.
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		if shouldBlock(req.URL.String()) {
			return fmt.Errorf("refusing to send request over insecure transport")
		}
		if previous != nil {
			return previous(req, via)
		}
		return nil
	}
	return &out
}

func nonNilContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func readBodyWithLimit(body io.Reader, limit int64) ([]byte, bool, error) {
	readLimit := limit
	canDetectOverflow := limit < maxInt64
	if canDetectOverflow {
		readLimit = limit + 1
	}
	reader := io.LimitReader(body, readLimit)
	payload, err := io.ReadAll(reader)
	if err != nil {
		return nil, false, err
	}
	if canDetectOverflow && int64(len(payload)) > limit {
		return payload[:limit], true, nil
	}
	return payload, false, nil
}

func isJSONContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = strings.TrimSpace(strings.Split(contentType, ";")[0])
	}
	mediaType = strings.ToLower(mediaType)
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

func isEventStreamContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = strings.TrimSpace(strings.Split(contentType, ";")[0])
	}
	return strings.EqualFold(mediaType, "text/event-stream")
}
