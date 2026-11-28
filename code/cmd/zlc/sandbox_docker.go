//go:build zenloop_sandbox_docker

package main

import (
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/docker"
)

func init() {
	sandboxFactories["docker"] = func(image string) (sandbox.Backend, error) {
		return docker.New(docker.Config{DiscoverEndpoint: true, Image: image})
	}
}
