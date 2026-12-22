package gateway

//go:generate go run github.com/cilium/ebpf/cmd/bpf2go -cc clang -target bpfel,bpfeb policy bpf/policy.c -- -I./bpf
//go:generate mockgen -source=store.go -destination=mock_store.go -package=gateway
