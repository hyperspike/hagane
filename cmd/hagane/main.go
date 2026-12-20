// Command hagane is the Hagane forge server. Until the Postgres store lands
// it serves the spec toolchain spike's fixture data on 127.0.0.1:8080:
// the API at /api/v1 and /api/ui, and the MCP gateway at /mcp.
//
//	curl -H 'Authorization: Bearer tok-alice' localhost:8080/api/v1/repos/acme/widgets
//	claude mcp add --transport http hagane http://localhost:8080/mcp --header 'Authorization: Bearer tok-agent-bob'
package main

import (
	"log"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/mcpgw"
	"github.com/hyperspike/hagane/internal/server"
)

const addr = "127.0.0.1:8080"

func main() {
	mux := http.NewServeMux()
	mux.Handle("/api/", server.New(server.NewFixture()))
	gw, err := mcpgw.New("http://"+addr+"/api/v1", &http.Client{Timeout: 30 * time.Second})
	if err != nil {
		log.Fatal(err)
	}
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return gw }, nil))
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Println("listening on", addr, "(/api/v1 with Bearer tok-alice, tok-bob, ...; /api/ui with __Host-session; /mcp)")
	log.Fatal(srv.ListenAndServe())
}
