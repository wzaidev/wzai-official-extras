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

const pluginABIVersion = 1

var gHost *C.host_api_t

//export wzai_plugin_init
func wzai_plugin_init(host *C.host_api_t, out **C.plugin_api_t) C.int {
	gHost = host
	api := (*C.plugin_api_t)(C.calloc(1, C.size_t(C.sizeof_plugin_api_t)))
	if api == nil {
		return 1
	}
	api.abi = pluginABIVersion
	// Host resolves plugin_call / plugin_shutdown by exported symbol name;
	// callFn / shutFn remain zero, like examples/plugins/echo.
	*out = api
	return 0
}

//export plugin_call
func plugin_call(method, payload *C.char) *C.char {
	m := C.GoString(method)
	p := C.GoString(payload)
	res := handleCall(m, p)
	if res == "" {
		return nil
	}
	return C.CString(res)
}

//export plugin_shutdown
func plugin_shutdown() {
	handleCall("plugin.shutdown", "")
}

func main() {}
