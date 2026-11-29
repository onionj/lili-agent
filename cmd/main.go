package main

import "github.com/onionj/lili-agent/internal/cli"

var version = "dev"

func main() {
	cli.Execute(version)
}
