package main

import (
	"os"

	"github.com/Rohan-Dora/RCode/internal/app"
)

func main() {
	os.Exit(app.Run(os.Args[1:]))
}
