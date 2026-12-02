// Package ipc is the local transport between the relay processes and the
// GUI: a Windows named pipe (unix socket elsewhere), JSON-RPC 2.0, one
// connection per relay process, authenticated by a per-user token file.
//
// OWNER: agent "bridge".
package ipc
