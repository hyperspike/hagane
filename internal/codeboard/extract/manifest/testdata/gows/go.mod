module example.com/app

go 1.24

require (
	example.com/lib v0.0.0
	example.com/other v1.0.0
	github.com/spf13/cobra v1.8.0
)

require golang.org/x/text v0.14.0 // indirect

replace example.com/lib => ./lib
