package legacy

import (
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func handleWeather() {}

func Register(s *server.MCPServer) {
	tool := mcp.NewTool("get_weather", mcp.WithDescription("Current weather for a city."))
	_ = tool
	s.AddTool(mcp.NewTool("get_forecast"), handleWeather)
}
