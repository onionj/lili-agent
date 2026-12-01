package main

import (
	"github.com/onionj/lili-agent/internal/cli"
	"github.com/onionj/lili-agent/internal/release"
)

func main() { cli.Execute(release.Version) }
