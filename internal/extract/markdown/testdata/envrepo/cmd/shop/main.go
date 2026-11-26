package main

import (
	"fmt"
	"os"
)

func main() { fmt.Println(os.Getenv("SHOP_URL")) }
