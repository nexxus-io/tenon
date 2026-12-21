module github.com/nexxus-io/tenon/starters/valkey

go 1.26.0

require (
	github.com/nexxus-io/tenon v0.0.0
	github.com/valkey-io/valkey-go v1.0.80
)

require (
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

replace github.com/nexxus-io/tenon => ../..
