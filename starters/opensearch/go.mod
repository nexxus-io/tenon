module github.com/nexxus-io/tenon/starters/opensearch

go 1.25

require (
	github.com/nexxus-io/tenon v0.0.0
	github.com/opensearch-project/opensearch-go/v4 v4.5.0
)

require github.com/stretchr/testify v1.11.1 // indirect

replace github.com/nexxus-io/tenon => ../..
