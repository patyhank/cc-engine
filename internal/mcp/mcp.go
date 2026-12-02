// Package mcp is a minimal MCP (JSON-RPC over stdio) server: initialize,
// tools/list, tools/call, notifications. Core tools: delegate (propose),
// task_wait, task_get, task_supplement, artifact_create, artifact_update,
// artifact_get, sessions_list. Extension tools are added from manifests.
//
// OWNER: agent "bridge".
package mcp
