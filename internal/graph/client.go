package graph

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/retry"
)

// DefaultBaseURL is the production Microsoft Graph API v1.0 endpoint.
const DefaultBaseURL = "https://graph.microsoft.com/v1.0"

// userAgentISV and userAgentApp fill Microsoft's decorated User-Agent form,
// ISV|<company>|<app>/<version> (MS-190). Microsoft's throttling guidance
// prioritizes traffic it can attribute to an app over undecorated clients,
// and support can find the app's requests by it.
const (
	userAgentISV = "onedrive-go"
	userAgentApp = "onedrive-go"
)

// UserAgent is the one User-Agent this client sends for a given build
// version.
func UserAgent(version string) string {
	if version == "" {
		version = "dev"
	}

	return "ISV|" + userAgentISV + "|" + userAgentApp + "/" + version
}

const (

	// maxErrBodySize caps error response body reads to prevent OOM from
	// malicious or buggy servers returning enormous error responses.
	maxErrBodySize = 64 * 1024

	// maxItemResponseSize caps a success-path driveItem body. Every other
	// response in this package is either streamed or already bounded; this one
	// is buffered whole to tell an empty success body apart from a real item,
	// so it needs its own ceiling. A driveItem is a few KB, so no legitimate
	// response approaches this.
	maxItemResponseSize = 1024 * 1024

	// defaultMaxListPages bounds the pages every non-delta paged listing asks
	// for (Client.maxListPages, which tests lower; askedPages counts them). A
	// buggy nextLink chain of ever new links would otherwise loop until the
	// process dies, and unlike delta these listings have no natural
	// terminator to fall back on; a circular one fails at its first repeat.
	defaultMaxListPages = 10000

	// defaultMaxDeltaPages is the upper bound on pages fetched by DeltaFolderAll.
	// A chain of ever new NextLinks would loop forever without this guard; a
	// circular one fails at its first repeat (askedPages).
	defaultMaxDeltaPages = 10000

	// maxRecursionDepth is the upper bound on folder nesting depth for
	// ListChildrenRecursive. Prevents stack overflow on pathological hierarchies
	// or circular references.
	defaultMaxRecursionDepth = 100
)

// TokenSource provides OAuth2 bearer tokens.
// Defined at the consumer (graph/) per "accept interfaces, return structs" —
// do not move this interface to the auth provider package.
//
// ctx is the context of the request the token is for: a call that has to
// wait for a token refresh waits no longer than ctx allows, and a failure
// caused by ctx carries context.Cause(ctx).
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// retryPolicies is the per-call-site retry configuration. It is one value
// rather than seven fields because the seven are configured together and read
// together: as separate fields, a caller could set three and silently inherit
// defaults for the rest, and nothing in the type said they were a set.
type retryPolicies struct {
	driveDiscovery       retry.Policy
	rootChildren         retry.Policy
	downloadMetadata     retry.Policy
	createFolderReadback retry.Policy
	simpleUploadMtime    retry.Policy
	fileCreate           retry.Policy
	copyDestination      retry.Policy
}

// urlValidators guard the server-supplied URLs the client will follow. They are
// grouped for the same reason as the policies: they are one safety decision,
// not five independent knobs.
type urlValidators struct {
	uploadURL   func(*url.URL) error
	copyMonitor func(*url.URL) error
	socketIO    func(*url.URL) error
	// downloadURL validates `@microsoft.graph.downloadUrl` before either
	// download route builds its request; nil means the content host
	// allow-list.
	downloadURL func(*url.URL) error
	// contentRedirect validates the content host a /content request
	// redirects to; nil means the content host allow-list.
	contentRedirect func(*url.URL) error
}

// Client is a pure HTTP client for the Microsoft Graph API. It handles request
// construction, authentication (including 401 token refresh), and error
// classification. Generic retry logic lives in retry.RetryTransport, while the
// client itself keeps only narrow Graph-quirk retries for documented
// misreported errors. This separation keeps generic resilience in the transport
// layer and preserves caller control (CLI: RetryTransport, sync: raw
// transport, single attempt, engine records failure for the engine retry
// sweep).
type Client struct {
	baseURL              string
	httpClient           *http.Client
	token                TokenSource
	logger               *slog.Logger
	userAgent            string
	authSuccessHook      func(context.Context)
	deltaPreferHeader    http.Header
	childrenPreferHeader http.Header
	maxDeltaPages        int
	maxListPages         int
	maxRecursionDepth    int
	policies             retryPolicies
	// retryJitter is the source the quirk retries' jitter is drawn from
	// (WithRetryJitter); nil draws none.
	retryJitter retry.JitterSource
	validators  urlValidators

	// stallTimeout bounds how long a body may make no progress: a transfer
	// body (the stall watchdog) and every other response body
	// (dispatchRequestWith): defaultStallTimeout, which tests shorten.
	stallTimeout time.Duration

	// abandonedLocal is the record this client's transfers hand stuck local
	// file calls to, bounded by maxAbandonedLocalCalls: a process holds at
	// most that many per client (one per account). When it has no room, a
	// transfer waits for its stuck call. A goroutine still in the record when
	// the process exits ends with it; the exit closes its file. Tests give a
	// client their own so the counts are theirs.
	abandonedLocal *abandonedLocalCalls

	// clampWarned is set once a modification time before 1900 has been
	// clamped, so the warning is given once per client.
	clampWarned atomic.Bool
}

// SetAuthenticatedSuccessHook installs a best-effort callback that runs after
// each successful authenticated Graph API response. Pre-authenticated upload,
// download, and copy-monitor URLs do not flow through this hook.
func (c *Client) SetAuthenticatedSuccessHook(hook func(context.Context)) {
	c.authSuccessHook = hook
}
