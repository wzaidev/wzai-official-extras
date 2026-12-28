//go:build cgo

package main

/*
#include <stdlib.h>
#include <stdint.h>

// Host API structs mirror wzai/pluginhost/abi_raw.go exactly.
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
)

const pluginABIVersion = 1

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
// stays valid until the next plugin_call (the host copies it immediately), so
// the previous response buffer is freed at the start of the next call.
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

//export plugin_shutdown
func plugin_shutdown() {
	_ = handleCall("plugin.shutdown", "")
	respMu.Lock()
	if lastResp != nil {
		C.free(unsafe.Pointer(lastResp))
		lastResp = nil
	}
	respMu.Unlock()
}

func main() {}
