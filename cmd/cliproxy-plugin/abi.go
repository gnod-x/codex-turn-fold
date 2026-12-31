//go:build cgo

package main

/*
#include <stdint.h>
#include <stdlib.h>

#ifdef __GLIBC__
#include <malloc.h>
#endif

// CPA hands large RPCs to the plugins via C.CBytes. Released C arenas
// are outside every Go runtime's heap limit. Trim idle pages only.
static void codex_turn_fold_trim(void) {
#ifdef __GLIBC__
    malloc_trim(0);
#endif
}

typedef struct { void* ptr; size_t len; } cliproxy_buffer;
typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);
typedef struct { uint32_t abi_version; void* host_ctx; cliproxy_host_call_fn call; cliproxy_host_free_fn free_buffer; } cliproxy_host_api;
typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);
typedef struct { uint32_t abi_version; cliproxy_plugin_call_fn call; cliproxy_plugin_free_fn free_buffer; cliproxy_plugin_shutdown_fn shutdown; } cliproxy_plugin_api;
extern int CodexTurnFoldPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void CodexTurnFoldPluginFree(void*, size_t);
extern void CodexTurnFoldPluginShutdown(void);
static int codex_turn_fold_call_host(cliproxy_host_api* api, const char* method, const uint8_t* request, size_t request_len, cliproxy_buffer* response) { return api->call(api->host_ctx, method, request, request_len, response); }
static void codex_turn_fold_free_host_buffer(cliproxy_host_api* api, void* ptr, size_t len) { api->free_buffer(ptr, len); }
*/
import "C"

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var codexTurnFoldABIState = struct {
	sync.RWMutex
	host         *C.cliproxy_host_api
	plugin       *codexTurnFoldPlugin
	shuttingDown bool
	inFlight     sync.WaitGroup
}{}

var initialRuntimeLimit = debug.SetMemoryLimit(-1)

// Waiting request calls retain only the immutable host buffer. This short
// lock includes decoding/encoding, never the upstream response lifetime.
var requestDecodeMu sync.Mutex
var largeAllocationPending atomic.Bool

const maxCGoBytesLen = C.size_t(1<<31 - 1)

const (
	logLevelInfo  = "info"
	logLevelWarn  = "warn"
	logLevelError = "error"
)

type abiEnvelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *abiError       `json:"error,omitempty"`
}
type abiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type abiLifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version,omitempty"`
}
type abiRequestInterceptRequest struct {
	pluginapi.RequestInterceptRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}
type abiRegistration struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginapi.Metadata `json:"metadata"`
	Capabilities  abiCapabilities    `json:"capabilities"`
}
type abiCapabilities struct {
	RequestInterceptor     bool `json:"request_interceptor"`
	ResponseInterceptor    bool `json:"response_interceptor,omitempty"`
	StreamChunkInterceptor bool `json:"response_stream_interceptor,omitempty"`
	RequestLifecyclePlugin bool `json:"request_lifecycle_plugin,omitempty"`
}
type abiHostLogRequest struct {
	HostCallbackID string         `json:"host_callback_id,omitempty"`
	Level          string         `json:"level"`
	Message        string         `json:"message"`
	Fields         map[string]any `json:"fields,omitempty"`
}
type hostCallbackIDKey struct{}

func withHostCallbackID(ctx context.Context, id string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(id) == "" {
		return ctx
	}
	return context.WithValue(ctx, hostCallbackIDKey{}, id)
}
func hostCallbackIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(hostCallbackIDKey{}).(string)
	return id
}

func pluginLog(ctx context.Context, level, message string, fields map[string]any) {
	if hostLog(hostCallbackIDFromContext(ctx), level, message, fields) {
		return
	}
	if len(fields) > 0 {
		log.Printf("%s %s fields=%v", level, message, fields)
	} else {
		log.Printf("%s %s", level, message)
	}
}

func hostLog(callbackID, level, message string, fields map[string]any) bool {
	codexTurnFoldABIState.RLock()
	host := codexTurnFoldABIState.host
	codexTurnFoldABIState.RUnlock()
	if host == nil || host.call == nil {
		return false
	}
	raw, err := json.Marshal(abiHostLogRequest{HostCallbackID: callbackID, Level: level, Message: message, Fields: fields})
	if err != nil {
		return false
	}
	method := C.CString(pluginabi.MethodHostLog)
	defer C.free(unsafe.Pointer(method))
	request := C.CBytes(raw)
	defer C.free(request)
	var response C.cliproxy_buffer
	status := C.codex_turn_fold_call_host(host, method, (*C.uint8_t)(request), C.size_t(len(raw)), &response)
	if response.ptr != nil && host.free_buffer != nil {
		defer C.codex_turn_fold_free_host_buffer(host, response.ptr, response.len)
	}
	if status != 0 {
		return false
	}
	if response.ptr == nil || response.len == 0 || response.len > maxCGoBytesLen {
		return true
	}
	var envelope abiEnvelope
	return json.Unmarshal(C.GoBytes(response.ptr, C.int(response.len)), &envelope) == nil && envelope.OK
}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if host == nil || plugin == nil {
		return 1
	}
	codexTurnFoldABIState.Lock()
	codexTurnFoldABIState.host = host
	codexTurnFoldABIState.shuttingDown = false
	codexTurnFoldABIState.Unlock()
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.CodexTurnFoldPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.CodexTurnFoldPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.CodexTurnFoldPluginShutdown)
	return 0
}

//export CodexTurnFoldPluginCall
func CodexTurnFoldPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeABIResponse(response, abiErrorEnvelope("invalid_method", "method is required"))
		return 0
	}
	var requestBytes []byte
	if request != nil && requestLen > 0 {
		if requestLen > maxCGoBytesLen {
			writeABIResponse(response, abiErrorEnvelope("request_too_large", "request payload is too large"))
			return 0
		}
		// The caller keeps the immutable C request alive until this call returns.
		// The folding engine only borrows it during this invocation.
		requestBytes = unsafe.Slice((*byte)(unsafe.Pointer(request)), int(requestLen))
	}
	raw, err := handleABIMethod(context.Background(), C.GoString(method), requestBytes)
	if err != nil {
		writeABIResponse(response, abiErrorEnvelope("plugin_error", err.Error()))
		return 0
	}
	writeABIResponse(response, raw)
	return 0
}

//export CodexTurnFoldPluginFree
func CodexTurnFoldPluginFree(ptr unsafe.Pointer, _ C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export CodexTurnFoldPluginShutdown
func CodexTurnFoldPluginShutdown() {
	codexTurnFoldABIState.Lock()
	codexTurnFoldABIState.shuttingDown = true
	codexTurnFoldABIState.plugin = nil
	codexTurnFoldABIState.host = nil
	codexTurnFoldABIState.Unlock()
	codexTurnFoldABIState.inFlight.Wait()
	debug.SetMemoryLimit(initialRuntimeLimit)
}

func handleABIMethod(ctx context.Context, method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		return handleRegister(ctx, method, request)
	}
	p, done, err := beginPluginCall()
	if err != nil {
		return nil, err
	}
	defer done()
	switch method {
	case pluginabi.MethodResponseInterceptAfter, pluginabi.MethodResponseInterceptStreamChunk, pluginabi.MethodRequestComplete:
		return p.handleGuardCallback(ctx, method, request)
	}
	var req abiRequestInterceptRequest
	if method != pluginabi.MethodRequestInterceptBefore && method != pluginabi.MethodRequestInterceptAfter {
		return abiErrorEnvelope("unknown_method", "unknown method: "+method), nil
	}
	requestDecodeMu.Lock()
	defer requestDecodeMu.Unlock()
	if p.cfg.Enabled && p.cfg.MemoryLimitMiB > 0 && len(request) >= 1<<20 {
		largeAllocationPending.Store(true)
		C.codex_turn_fold_trim()
	}

	cfg := p.cfg
	if method == pluginabi.MethodRequestInterceptBefore {
		// A base64 envelope cannot carry more than three bytes per four
		// characters. No decoded copy is needed if admission is certain.
		if cfg.UpstreamDomains != nil && cfg.MaxLargeInFlight == 0 &&
			(cfg.MaxRequestBytes == 0 || (len(request)+3)/4*3 <= cfg.MaxRequestBytes) {
			return abiOKEnvelope(pluginapi.RequestInterceptResponse{})
		}
	}
	if cfg.Enabled && cfg.MemoryLimitMiB > 0 && len(request) >= 1<<20 {
		defer debug.FreeOSMemory()
	} else {
		defer p.reclaimRequestMemory()
	}
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, err
	}
	var resp pluginapi.RequestInterceptResponse
	if method == pluginabi.MethodRequestInterceptBefore {
		resp, err = p.InterceptRequestBeforeAuth(withHostCallbackID(ctx, req.HostCallbackID), req.RequestInterceptRequest)
	} else {
		resp, err = p.InterceptRequestAfterAuth(withHostCallbackID(ctx, req.HostCallbackID), req.RequestInterceptRequest)
	}
	return abiOKEnvelopeWithError(resp, err)
}

// Decode only the fields used by the guard. Some schema versions repeat the
// full request and preceding stream chunks in each callback.
func (p *codexTurnFoldPlugin) handleGuardCallback(ctx context.Context, method string, request []byte) ([]byte, error) {
	var req struct {
		RequestID      string
		HostCallbackID string `json:"host_callback_id,omitempty"`
		Stream         bool
		ChunkIndex     int
	}
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, fmt.Errorf("invalid compaction callback")
	}
	ctx = withHostCallbackID(ctx, req.HostCallbackID)
	if method == pluginabi.MethodRequestComplete {
		defer p.reclaimRequestMemory()
		if largeAllocationPending.Swap(false) {
			C.codex_turn_fold_trim()
		}
		return abiOKEnvelopeWithError(struct{}{}, p.HandleRequestComplete(ctx, pluginapi.RequestCompletion{
			RequestID: req.RequestID, Stream: req.Stream,
		}))
	}
	if p.guard.lookup(req.RequestID) == nil {
		return abiOKEnvelope(struct{}{})
	}
	var payload struct{ Body []byte }
	if err := json.Unmarshal(request, &payload); err != nil {
		return nil, fmt.Errorf("invalid compaction payload")
	}
	if method == pluginabi.MethodResponseInterceptAfter {
		resp, err := p.InterceptResponse(ctx, pluginapi.ResponseInterceptRequest{RequestID: req.RequestID, Body: payload.Body})
		return abiOKEnvelopeWithError(resp, err)
	}
	resp, err := p.InterceptStreamChunk(ctx, pluginapi.StreamChunkInterceptRequest{
		RequestID: req.RequestID, Body: payload.Body, ChunkIndex: req.ChunkIndex,
	})
	return abiOKEnvelopeWithError(resp, err)
}

func handleRegister(ctx context.Context, method string, request []byte) ([]byte, error) {
	var req abiLifecycleRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, err
	}
	schema := negotiatedSchemaVersion(req.SchemaVersion)
	plugin, err := buildPlugin(req.ConfigYAML)
	if err == nil && schema < 2 && plugin.Capabilities.RequestLifecyclePlugin != nil {
		err = fmt.Errorf("request tracking requires schema version 2 or later")
	}
	if err != nil {
		codexTurnFoldABIState.RLock()
		previous := codexTurnFoldABIState.plugin
		codexTurnFoldABIState.RUnlock()
		if method == pluginabi.MethodPluginReconfigure && previous != nil {
			pluginLog(ctx, logLevelError, "codex-turn-fold rejected new config, still using the previous valid config", map[string]any{"error": err.Error()})
			return abiOKEnvelope(newABIRegistration(pluginMetadata(), schema, previous))
		}
		return nil, err
	}
	p, ok := plugin.Capabilities.RequestInterceptor.(*codexTurnFoldPlugin)
	if !ok || p == nil {
		return nil, fmt.Errorf("codex-turn-fold registration returned invalid interceptor")
	}
	codexTurnFoldABIState.Lock()
	// A reload only changes admission for new requests. Keep callbacks and
	// the shared tracker registered so in-flight requests can finish.
	if previous := codexTurnFoldABIState.plugin; method == pluginabi.MethodPluginReconfigure && previous != nil {
		p.routes = previous.routes
		if previous.guard != nil {
			p.guard = previous.guard
		}
		if previous.slots != nil {
			p.slots = previous.slots
		}
	}
	limit := initialRuntimeLimit
	if p.cfg.Enabled && p.cfg.MemoryLimitMiB > 0 {
		limit = int64(p.cfg.MemoryLimitMiB) << 20
	}
	debug.SetMemoryLimit(limit)
	codexTurnFoldABIState.plugin = p
	codexTurnFoldABIState.shuttingDown = false
	codexTurnFoldABIState.Unlock()
	return abiOKEnvelope(newABIRegistration(plugin.Metadata, schema, p))
}

func negotiatedSchemaVersion(hostVersion uint32) uint32 {
	if hostVersion == 0 {
		return 1
	}
	if hostVersion < pluginabi.SchemaVersion {
		return hostVersion
	}
	return pluginabi.SchemaVersion
}
func newABIRegistration(metadata pluginapi.Metadata, schema uint32, p *codexTurnFoldPlugin) abiRegistration {
	guarded := p.guard != nil
	return abiRegistration{SchemaVersion: schema, Metadata: metadata, Capabilities: abiCapabilities{
		RequestInterceptor: true, ResponseInterceptor: guarded, StreamChunkInterceptor: guarded, RequestLifecyclePlugin: guarded || p.slots != nil,
	}}
}
func beginPluginCall() (*codexTurnFoldPlugin, func(), error) {
	codexTurnFoldABIState.Lock()
	defer codexTurnFoldABIState.Unlock()
	if codexTurnFoldABIState.shuttingDown {
		return nil, nil, fmt.Errorf("codex-turn-fold plugin is shutting down")
	}
	if codexTurnFoldABIState.plugin == nil {
		return nil, nil, fmt.Errorf("codex-turn-fold plugin is not registered")
	}
	codexTurnFoldABIState.inFlight.Add(1)
	return codexTurnFoldABIState.plugin, codexTurnFoldABIState.inFlight.Done, nil
}
func abiOKEnvelopeWithError(v any, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	return abiOKEnvelope(v)
}
func abiOKEnvelope(v any) ([]byte, error) {
	// Encode the folded body once, avoiding a second full base64 copy.
	return json.Marshal(struct {
		OK     bool `json:"ok"`
		Result any  `json:"result"`
	}{true, v})
}
func abiErrorEnvelope(code, message string) []byte {
	raw, _ := json.Marshal(abiEnvelope{OK: false, Error: &abiError{Code: code, Message: message}})
	return raw
}
func writeABIResponse(response *C.cliproxy_buffer, raw []byte) {
	if response == nil || len(raw) == 0 {
		return
	}
	ptr := C.CBytes(raw)
	if ptr != nil {
		response.ptr = ptr
		response.len = C.size_t(len(raw))
	}
}

func (p *codexTurnFoldPlugin) reclaimRequestMemory() {

	limit := p.cfg.MemoryLimitMiB

	if p.cfg.Enabled && limit > 0 {
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		if stats.HeapSys-stats.HeapReleased > uint64(limit)<<20 {
			debug.FreeOSMemory()
		}
	}
}
