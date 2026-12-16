package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);

typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	cliproxy_host_call_fn call;
	cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;

typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);

typedef struct {
	uint32_t abi_version;
	cliproxy_plugin_call_fn call;
	cliproxy_plugin_free_fn free_buffer;
	cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;

extern int MCPBridgeCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void MCPBridgeFree(void*, size_t);
extern void MCPBridgeShutdown(void);

static const cliproxy_host_api* mcp_bridge_host;

static void mcp_bridge_store_host(const cliproxy_host_api* host) {
	mcp_bridge_host = host;
}

static int mcp_bridge_call_host(const char* method, const uint8_t* request, size_t request_len, cliproxy_buffer* response) {
	if (mcp_bridge_host == NULL || mcp_bridge_host->call == NULL) {
		return 1;
	}
	return mcp_bridge_host->call(mcp_bridge_host->host_ctx, method, request, request_len, response);
}

static void mcp_bridge_free_host_buffer(void* ptr, size_t len) {
	if (mcp_bridge_host != NULL && mcp_bridge_host->free_buffer != NULL && ptr != NULL) {
		mcp_bridge_host->free_buffer(ptr, len);
	}
}
*/
import "C"

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type abiEnvelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *abiError       `json:"error,omitempty"`
}

type abiError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

type lifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

type managementRPCRequest struct {
	pluginapi.ManagementRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type hostModelExecutionRPC struct {
	pluginapi.HostModelExecutionRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type hostLogRPC struct {
	Level          string         `json:"level"`
	Message        string         `json:"message"`
	Fields         map[string]any `json:"fields,omitempty"`
	HostCallbackID string         `json:"host_callback_id,omitempty"`
}

type abiRegistration struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginapi.Metadata `json:"metadata"`
	Capabilities  abiCapabilities    `json:"capabilities"`
}

type abiCapabilities struct {
	ManagementAPI bool `json:"management_api"`
}

var abiState = struct {
	sync.Mutex
	plugin       *mcpBridgePlugin
	metadata     pluginapi.Metadata
	shuttingDown bool
	inFlight     sync.WaitGroup
	hostAttached bool
}{}

const maxCGoRequestLen = C.size_t(1<<31 - 1)

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if host == nil || plugin == nil {
		return 1
	}
	C.mcp_bridge_store_host(host)
	abiState.Lock()
	abiState.shuttingDown = false
	abiState.hostAttached = true
	abiState.Unlock()

	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.MCPBridgeCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.MCPBridgeFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.MCPBridgeShutdown)
	return 0
}

//export MCPBridgeCall
func MCPBridgeCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeABIResponse(response, errorEnvelope("invalid_method", "method is required", 0))
		return 0
	}
	if requestLen > maxCGoRequestLen {
		writeABIResponse(response, errorEnvelope("request_too_large", "request payload is too large", 0))
		return 0
	}
	var reqBytes []byte
	if request != nil && requestLen > 0 {
		reqBytes = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	raw, err := handleABIMethod(C.GoString(method), reqBytes)
	if err != nil {
		raw = errorEnvelope("plugin_error", err.Error(), http.StatusBadGateway)
	}
	writeABIResponse(response, raw)
	return 0
}

//export MCPBridgeFree
func MCPBridgeFree(pointer unsafe.Pointer, _ C.size_t) {
	if pointer != nil {
		C.free(pointer)
	}
}

//export MCPBridgeShutdown
func MCPBridgeShutdown() {
	abiState.Lock()
	if abiState.shuttingDown {
		abiState.Unlock()
		return
	}
	abiState.shuttingDown = true
	abiState.plugin = nil
	abiState.Unlock()

	abiState.inFlight.Wait()

	abiState.Lock()
	abiState.hostAttached = false
	C.mcp_bridge_store_host(nil)
	abiState.Unlock()
}

func writeABIResponse(response *C.cliproxy_buffer, payload []byte) {
	if response == nil || len(payload) == 0 {
		return
	}
	ptr := C.malloc(C.size_t(len(payload)))
	if ptr == nil {
		return
	}
	dst := unsafe.Slice((*byte)(ptr), len(payload))
	copy(dst, payload)
	response.ptr = ptr
	response.len = C.size_t(len(payload))
}

func okEnvelope(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(abiEnvelope{OK: true, Result: raw})
}

func errorEnvelope(code, msg string, httpStatus int) []byte {
	b, _ := json.Marshal(abiEnvelope{
		OK:    false,
		Error: &abiError{Code: code, Message: msg, HTTPStatus: httpStatus},
	})
	return b
}

func callHost(method string, req any) (json.RawMessage, error) {
	abiState.Lock()
	attached := abiState.hostAttached
	abiState.Unlock()
	if !attached {
		return nil, errors.New("host callback is not attached")
	}
	reqBytes, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))

	var reqPtr *C.uint8_t
	if len(reqBytes) > 0 {
		reqPtr = (*C.uint8_t)(unsafe.Pointer(&reqBytes[0]))
	}
	var respBuf C.cliproxy_buffer
	rc := C.mcp_bridge_call_host(cMethod, reqPtr, C.size_t(len(reqBytes)), &respBuf)
	if respBuf.ptr != nil {
		defer C.mcp_bridge_free_host_buffer(respBuf.ptr, respBuf.len)
	}
	if rc != 0 {
		return nil, fmt.Errorf("host call %s failed with code %d", method, int(rc))
	}
	if respBuf.ptr == nil || respBuf.len == 0 {
		return nil, nil
	}
	raw := C.GoBytes(respBuf.ptr, C.int(respBuf.len))
	var env abiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode host response for %s: %w", method, err)
	}
	if !env.OK {
		if env.Error != nil {
			return nil, errors.New(env.Error.Message)
		}
		return nil, fmt.Errorf("host call %s returned error", method)
	}
	return env.Result, nil
}

type nativeModelHost struct {
	hostCallbackID string
}

func (h nativeModelHost) Execute(req pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
	raw, err := callHost(pluginabi.MethodHostModelExecute, hostModelExecutionRPC{
		HostModelExecutionRequest: req,
		HostCallbackID:            h.hostCallbackID,
	})
	if err != nil {
		return pluginapi.HostModelExecutionResponse{}, err
	}
	var resp pluginapi.HostModelExecutionResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return pluginapi.HostModelExecutionResponse{}, err
	}
	return resp, nil
}

func (nativeModelHost) Catalog() ([]catalogModel, error) {
	raw, err := callHost(pluginabi.MethodHostAuthModels, pluginapi.HostAuthModelsRequest{})
	if err != nil {
		return nil, err
	}
	var inv pluginapi.HostAuthModelsResponse
	if err := json.Unmarshal(raw, &inv); err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	out := make([]catalogModel, 0, 64)
	for _, cred := range inv.Credentials {
		prov := strings.TrimSpace(cred.Provider)
		for _, m := range cred.Models {
			m = strings.TrimSpace(m)
			if m == "" || seen[m] {
				continue
			}
			seen[m] = true
			out = append(out, catalogModel{Provider: prov, Model: m})
		}
	}
	return out, nil
}

func (h nativeModelHost) Log(level, message string, fields map[string]any) {
	_, _ = callHost(pluginabi.MethodHostLog, hostLogRPC{
		Level:          level,
		Message:        message,
		Fields:         fields,
		HostCallbackID: h.hostCallbackID,
	})
}

func registerPlugin(raw []byte) ([]byte, error) {
	var req lifecycleRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("decode lifecycle request: %w", err)
		}
	}
	abiState.Lock()
	if abiState.shuttingDown {
		abiState.Unlock()
		return nil, errors.New("plugin is shutting down")
	}
	prev := abiState.plugin
	abiState.Unlock()

	p, meta, err := newMCPBridgePlugin(req.ConfigYAML, prev)
	if err != nil {
		return nil, err
	}
	abiState.Lock()
	abiState.plugin = p
	abiState.metadata = meta
	abiState.Unlock()

	schemaVer := uint32(2)
	if req.SchemaVersion >= pluginabi.SchemaVersionRawManagementResponse {
		schemaVer = pluginabi.SchemaVersionRawManagementResponse
	}
	return okEnvelope(abiRegistration{
		SchemaVersion: schemaVer,
		Metadata:      meta,
		Capabilities:  abiCapabilities{ManagementAPI: true},
	})
}

func handleABIMethod(method string, raw []byte) ([]byte, error) {
	if method == pluginabi.MethodPluginRegister || method == pluginabi.MethodPluginReconfigure {
		return registerPlugin(raw)
	}
	if method == pluginabi.MethodPluginQuiesce || method == pluginabi.MethodPluginShutdown {
		return okEnvelope(map[string]any{})
	}
	if method == pluginabi.MethodManagementRegister {
		return okEnvelope(mcpManagementRegistration())
	}

	abiState.Lock()
	if abiState.shuttingDown || abiState.plugin == nil {
		abiState.Unlock()
		return nil, errors.New("mcp-bridge is not initialized")
	}
	p := abiState.plugin
	abiState.inFlight.Add(1)
	abiState.Unlock()
	defer abiState.inFlight.Done()

	switch method {
	case pluginabi.MethodManagementHandle:
		var rpcReq managementRPCRequest
		if err := json.Unmarshal(raw, &rpcReq); err != nil {
			return nil, err
		}
		return okEnvelope(handleManagementRequest(p, nativeModelHost{hostCallbackID: rpcReq.HostCallbackID}, rpcReq.ManagementRequest))
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method, 0), nil
	}
}

func main() {}
