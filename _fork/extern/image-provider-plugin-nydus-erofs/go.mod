module github.com/ai-on-gke/image-provider-plugin-nydus-erofs

go 1.27.0

replace github.com/ai-on-gke/image-provider-plugin => ../image-provider-plugin

require (
	github.com/ai-on-gke/image-provider-plugin v0.0.0-00010101000000-000000000000
	github.com/hanwen/go-fuse/v2 v2.7.2
	github.com/klauspost/compress v1.18.7
	github.com/pierrec/lz4/v4 v4.1.22
	github.com/zeebo/blake3 v0.3.0
	go.uber.org/goleak v1.3.0
	golang.org/x/sync v0.22.0
	google.golang.org/grpc v1.83.2
	pgregory.net/rapid v1.3.0
)

require (
	golang.org/x/net v0.58.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	golang.org/x/text v0.41.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)
