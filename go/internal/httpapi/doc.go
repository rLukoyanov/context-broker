// Package httpapi exposes the service layer as the REST API under /v1 and as
// a Streamable HTTP MCP endpoint at /v1/mcp.
//
// REST handlers authenticate Bearer tokens (admin token from config, or a
// session token whose SHA-256 hash is stored in sessions.token_hash), validate
// the strict JSON body, call the service and map *apperr.Error to the stable
// {"error":{code,message,retryable,details,request_id}} envelope. The MCP
// endpoint accepts session tokens only and binds every MCP server instance
// (and its Mcp-Session-Id transport session) to that authenticated session.
// App.MCPHandler exposes the same MCP endpoint standalone (used by cmd/cb-mcp
// for its HTTP transport and by cmd/cb-smoke), while NewMCPServerForToken
// builds a session-scoped server for the stdio transport.
package httpapi
