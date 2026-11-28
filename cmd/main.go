package main

import (
	"github.com/onionj/lili-agent/internal/cli"
	"fmt"
)

var version string

func main() {
	fmt.Println("build version: " + version + "\n")
	cli.Execute()
}
