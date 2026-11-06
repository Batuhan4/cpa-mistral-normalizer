//go:build cabitest

// This file is compiled only with -tags cabitest. It provides a minimal C-ABI
// host table so the exported entry points can be exercised in-process. It is
// never part of a release build.

package main

/*
#include "cabi.h"
extern int cmnTestHostCall(void*, char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cmnTestHostFree(void*, size_t);
*/
import "C"

import (
	"unsafe"
)

var testHostAPI *C.cliproxy_host_api

//export cmnTestHostCall
func cmnTestHostCall(hostCtx unsafe.Pointer, method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	return 1 // this plugin never calls the host
}

//export cmnTestHostFree
func cmnTestHostFree(ptr unsafe.Pointer, length C.size_t) {
	C.free(ptr)
}

// cabiTestInit calls cliproxy_plugin_init with a host table built to spec.
func cabiTestInit(abi uint32, nilHost, nilPlugin, nilCall bool) (rc int, pluginABI uint32, complete bool) {
	if testHostAPI == nil {
		testHostAPI = (*C.cliproxy_host_api)(C.malloc(C.size_t(unsafe.Sizeof(C.cliproxy_host_api{}))))
	}
	testHostAPI.abi_version = C.uint32_t(abi)
	testHostAPI.host_ctx = nil
	testHostAPI.call = C.cliproxy_host_call_fn(C.cmnTestHostCall)
	testHostAPI.free_buffer = C.cliproxy_host_free_fn(C.cmnTestHostFree)
	if nilCall {
		testHostAPI.call = nil
	}
	plugin := (*C.cliproxy_plugin_api)(C.calloc(1, C.size_t(unsafe.Sizeof(C.cliproxy_plugin_api{}))))
	defer C.free(unsafe.Pointer(plugin))
	host := testHostAPI
	if nilHost {
		host = nil
	}
	target := plugin
	if nilPlugin {
		target = nil
	}
	rc = int(cliproxy_plugin_init(host, target))
	complete = plugin.call != nil && plugin.free_buffer != nil && plugin.shutdown != nil
	return rc, uint32(plugin.abi_version), complete
}

// cabiTestCall drives cliproxyPluginCall exactly as the host does: C strings,
// C buffers, then plugin free_buffer on the response.
func cabiTestCall(method *string, request []byte, requestLen int, nilResponse bool) (int, []byte) {
	var cMethod *C.char
	if method != nil {
		cMethod = C.CString(*method)
		defer C.free(unsafe.Pointer(cMethod))
	}
	var cReq *C.uint8_t
	if len(request) > 0 {
		cReq = (*C.uint8_t)(C.CBytes(request))
		defer C.free(unsafe.Pointer(cReq))
	}
	var resp *C.cliproxy_buffer
	if !nilResponse {
		resp = (*C.cliproxy_buffer)(C.calloc(1, C.size_t(unsafe.Sizeof(C.cliproxy_buffer{}))))
		defer C.free(unsafe.Pointer(resp))
	}
	rc := int(cliproxyPluginCall(cMethod, cReq, C.size_t(requestLen), resp))
	var out []byte
	if resp != nil && resp.ptr != nil {
		out = C.GoBytes(resp.ptr, C.int(resp.len))
		cliproxyPluginFree(resp.ptr, resp.len)
	}
	return rc, out
}

func cabiTestShutdown() {
	cliproxyPluginShutdown()
}
