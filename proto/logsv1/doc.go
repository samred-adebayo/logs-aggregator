// Package logsv1 is the wire contract between the agent and the hub: the
// generated Go code for logs.proto. Regenerate it after editing the .proto;
// building needs no protoc.
package logsv1

//go:generate protoc --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative logs.proto
