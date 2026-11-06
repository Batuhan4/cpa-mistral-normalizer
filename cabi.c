/* Definitions live here, not in a cgo preamble: a Go file with //export may
 * only declare C symbols, and a static in a preamble would be duplicated per
 * translation unit. */
#include <string.h>

#include "cabi.h"
#include "_cgo_export.h"

/* The host API table is owned by CPA and stays valid until CPA has called our
 * shutdown. It is published with release/acquire atomics.
 * This plugin never calls back into the host; the table is kept only so the
 * ABI contract (store at init, clear at shutdown) is honoured. */
static const cliproxy_host_api* cmn_host = NULL;

void cmn_store_host(const cliproxy_host_api* host) {
	__atomic_store_n(&cmn_host, host, __ATOMIC_RELEASE);
}

/* Unlike C.CBytes, returns NULL instead of aborting the process when malloc fails. */
void* cmn_copy_out(const void* src, size_t len) {
	if (src == NULL || len == 0) {
		return NULL;
	}
	void* dst = malloc(len);
	if (dst != NULL) {
		memcpy(dst, src, len);
	}
	return dst;
}

void cmn_set_plugin_api(cliproxy_plugin_api* plugin, uint32_t abi_version) {
	plugin->abi_version = abi_version;
	plugin->call = (cliproxy_plugin_call_fn)cliproxyPluginCall;
	plugin->free_buffer = (cliproxy_plugin_free_fn)cliproxyPluginFree;
	plugin->shutdown = (cliproxy_plugin_shutdown_fn)cliproxyPluginShutdown;
}
