// Package proxy provides a fixed-upstream HTTP proxy with Responses folding.
package proxy

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strings"
	"time"

	"github.com/gnod-x/codex-turn-fold/internal/fold"
)

type Handler struct {
	cfg       Config
	proxy     *httputil.ReverseProxy
	transport *http.Transport
	logger    *slog.Logger
	slots     chan struct{}
	clientKey string
}

func New(cfg Config, logger *slog.Logger) (*Handler, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	target, _ := parseUpstream(cfg.Upstream)
	upstreamKey, err := keyFromEnv(cfg.UpstreamKeyEnv)
	if err != nil {
		return nil, err
	}
	clientKey, err := keyFromEnv(cfg.ClientKeyEnv)
	if err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   cfg.MaxInFlight,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: cfg.ResponseHeaderTimeout,
		DisableCompression:    true,
	}
	h := &Handler{cfg: cfg, transport: transport, logger: logger, slots: make(chan struct{}, cfg.MaxInFlight), clientKey: clientKey}
	h.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			// The public endpoint is /v1/*, while target already includes its
			// own API prefix (for example /v1 or /api/v1).
			if strings.HasPrefix(r.Out.URL.Path, "/v1/") {
				r.Out.URL.Path = strings.TrimPrefix(r.Out.URL.Path, "/v1")
				if strings.HasPrefix(r.Out.URL.RawPath, "/v1/") {
					r.Out.URL.RawPath = strings.TrimPrefix(r.Out.URL.RawPath, "/v1")
				} else {
					r.Out.URL.RawPath = ""
				}
			}
			r.SetURL(target)
			r.Out.Header.Del("Proxy-Authorization")
			if upstreamKey != "" {
				r.Out.Header.Set("Authorization", "Bearer "+upstreamKey)
			} else if clientKey != "" {
				// A token protecting this listener is never an upstream API key.
				r.Out.Header.Del("Authorization")
			}
		},
		Transport:     transport,
		FlushInterval: -1, // Flush every write, including the first SSE frame.
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
			if r.Context().Err() == nil {
				logger.Warn("upstream request failed")
				writeError(w, http.StatusBadGateway, "upstream_error", "upstream request failed")
			}
		},
	}
	return h, nil
}

func keyFromEnv(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	value, ok := os.LookupEnv(name)
	if !ok || value == "" {
		return "", errors.New("configured credential environment variable is unset or empty: " + name)
	}
	if strings.ContainsAny(value, "\r\n") {
		return "", errors.New("credential environment variable must not contain line breaks: " + name)
	}
	return value, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "{\"status\":\"ok\"}\n")
		}
		return
	}
	if h.clientKey != "" && !validBearer(r.Header.Get("Authorization"), h.clientKey) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid local proxy credential")
		return
	}
	if !apiPath(r.URL.Path) {
		writeError(w, http.StatusNotFound, "not_found", "use /v1 API endpoints")
		return
	}
	if r.Header.Get("Upgrade") != "" {
		writeError(w, http.StatusNotImplemented, "unsupported_upgrade", "use HTTP Responses with SSE; WebSocket folding is not supported")
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, "proxy_busy", "local proxy concurrency limit reached")
		return
	}
	shouldFold := r.Method == http.MethodPost && (r.URL.Path == "/v1/responses" || r.URL.Path == "/responses")
	if encoding := r.Header.Get("Content-Encoding"); shouldFold && encoding != "" && !strings.EqualFold(encoding, "identity") {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_encoding", "Responses folding requires an uncompressed JSON request")
		return
	}
	if r.ContentLength > h.cfg.MaxBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "request exceeds max_body_bytes")
		return
	}
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(io.LimitReader(r.Body, h.cfg.MaxBodyBytes+1))
		_ = r.Body.Close()
		if err != nil {
			writeError(w, http.StatusBadRequest, "body_read_error", "could not read request body")
			return
		}
	}
	if int64(len(body)) > h.cfg.MaxBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "request exceeds max_body_bytes")
		return
	}
	if shouldFold {
		var model struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(body, &model) == nil && h.cfg.Fold.ModelAllowed(model.Model, model.Model) {
			if result, ok := fold.Request(body, h.cfg.Fold); ok {
				h.logger.Info("folded Responses input", "original_turns", result.OriginalTurns,
					"epochs", result.Epochs, "kept_turns", result.KeptTurns,
					"original_bytes", len(body), "folded_bytes", len(result.Body))
				body = result.Body
				// Integrity headers describe the original bytes, so they cannot
				// be forwarded after rewriting the request body.
				for _, name := range []string{"Content-MD5", "Digest", "Content-Digest", "Repr-Digest"} {
					r.Header.Del(name)
				}
				r.Trailer = nil
			}
		}
	}
	r.Body = http.NoBody
	if len(body) != 0 {
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	r.GetBody = nil // Do not make a generation request replayable by Transport.
	h.proxy.ServeHTTP(w, r)
}

func (h *Handler) CloseIdleConnections() { h.transport.CloseIdleConnections() }

func apiPath(path string) bool {
	return strings.HasPrefix(path, "/v1/") || path == "/responses" || strings.HasPrefix(path, "/responses/") || path == "/models"
}

func validBearer(header, expected string) bool {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	a, b := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{
		"type": "proxy_error", "code": code, "message": message,
	}})
}
