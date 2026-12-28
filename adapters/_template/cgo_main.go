//go:build cgo

package main

/*
#include <stdlib.h>
#include <stdint.h>

// These structs must match wzai/pluginhost/abi_raw.go exactly.
typedef struct {
	uint64_t abi;
	uintptr_t callFn;
	uint64_t slot;
} host_api_t;

typedef struct {
	uint64_t abi;
	uintptr_t callFn;
	uintptr_t shutFn;
} plugin_api_t;
*/
import "C"

import (
	"sync"
	"unsafe"

	"github.com/wzaidev/wzai-official-extras/sdk"
)

const pluginABIVersion = sdk.ABIVersion

var gHost *C.host_api_t

var (
	respMu   sync.Mutex
	lastResp *C.char
)

// wzai_plugin_init performs the ABI handshake. The host resolves plugin_call
// and plugin_shutdown by exported symbol name because callFn/shutFn stay 0
// (Go c-shared exports only the //export functions).
//
//export wzai_plugin_init
func wzai_plugin_init(host *C.host_api_t, out **C.plugin_api_t) C.int {
	gHost = host
	api := (*C.plugin_api_t)(C.calloc(1, C.size_t(C.sizeof_plugin_api_t)))
	if api == nil {
		return 1
	}
	api.abi = pluginABIVersion
	*out = api
	return 0
}

// plugin_call is the single host -> plugin entry point. The returned C string
// is owned by the plugin and stays valid until the next plugin_call (the host
// copies it immediately after the call), so the previous response buffer is
// freed at the start of the next call.
//
//export plugin_call
func plugin_call(method, payload *C.char) *C.char {
	m := ""
	if method != nil {
		m = C.GoString(method)
	}
	p := ""
	if payload != nil {
		p = C.GoString(payload)
	}

	respMu.Lock()
	if lastResp != nil {
		C.free(unsafe.Pointer(lastResp))
		lastResp = nil
	}
	respMu.Unlock()

	res := handleCall(m, p)
	if res == "" {
		return nil
	}

	respMu.Lock()
	lastResp = C.CString(res)
	out := lastResp
	respMu.Unlock()
	return out
}

// plugin_shutdown is the exported shutdown symbol. The host normally calls
// the "plugin.shutdown" RPC method; this symbol keeps the ABI contract for
// hosts that invoke shutFn directly.
//
//export plugin_shutdown
func plugin_shutdown() {
	_ = handleCall(sdk.MethodPluginShutdown, "")
	respMu.Lock()
	if lastResp != nil {
		C.free(unsafe.Pointer(lastResp))
		lastResp = nil
	}
	respMu.Unlock()
}

func main() {}
