module github.com/tfukaza/zenloop/experiments/messaging

go 1.26.0

require github.com/valkey-io/valkey-go v1.0.79

require github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect

require (
	github.com/tfukaza/zenloop v0.0.0
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.42.0 // indirect
)

replace github.com/tfukaza/zenloop => ../..
