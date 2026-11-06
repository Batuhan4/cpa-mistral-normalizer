package main

/*
#include "cabi.h"
*/
import "C"

import (
	"unsafe"
)

// abiVersion is the CLIProxyAPI native plugin C ABI this library speaks.
const abiVersion uint32 = 1

// maxRequestBytes is a hard ceiling on one host->plugin request. Larger
// requests are refused; the host then keeps the response unchanged.
const maxRequestBytes = 1 << 30

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) (rc C.int) {
	defer func() {
		if recover() != nil {
			rc = 1
		}
	}()
	if host == nil || plugin == nil {
		return 1
	}
	// Refuse to load against a host speaking a different C ABI instead of
	// guessing at struct layouts.
	if uint32(host.abi_version) != abiVersion || host.call == nil || host.free_buffer == nil {
		return 1
	}
	// The host table is stored only so shutdown can clear it; this plugin
	// never calls back into the host.
	C.cmn_store_host(host)
	C.cmn_set_plugin_api(plugin, C.uint32_t(abiVersion))
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) (rc C.int) {
	defer func() {
		if recover() != nil {
			rc = 1
			func() {
				defer func() { _ = recover() }()
				writeResponse(response, errorEnvelope(codeInternal, "internal error"))
			}()
		}
	}()
	if response == nil {
		return 1
	}
	response.ptr = nil
	response.len = 0
	if method == nil {
		writeResponse(response, errorEnvelope(codeInvalidMethod, "method is required"))
		return 1
	}
	name := C.GoString(method)
	if uint64(requestLen) > maxRequestBytes {
		writeResponse(response, errorEnvelope(codeTooLarge, "request is too large"))
		return 1
	}
	var req []byte
	if request != nil && requestLen > 0 {
		// A read-only view of host memory that is valid for this call only.
		// encoding/json copies everything it keeps, and nothing retains the
		// view after dispatch returns.
		req = unsafe.Slice((*byte)(unsafe.Pointer(request)), int(requestLen))
	}
	out, ok := thePlugin.dispatch(name, req)
	if !writeResponse(response, out) {
		return 1
	}
	if !ok {
		return 1
	}
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, length C.size_t) {
	defer func() { _ = recover() }()
	if ptr != nil {
		C.free(ptr)
	}
	_ = length
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {
	defer func() { _ = recover() }()
	C.cmn_store_host(nil)
}

// writeResponse copies raw into C memory owned by the host until it calls
// cliproxyPluginFree. Returns false when nothing could be written.
func writeResponse(response *C.cliproxy_buffer, raw []byte) bool {
	if response == nil || len(raw) == 0 {
		return false
	}
	ptr := C.cmn_copy_out(unsafe.Pointer(&raw[0]), C.size_t(len(raw)))
	if ptr == nil {
		return false
	}
	response.ptr = ptr
	response.len = C.size_t(len(raw))
	return true
}
