# My Exact Patches (Diff Summary)

## 1. golib/webrtc/peer.go — ICE-TCP (after SetICEUDPMux, ~line 234)
```go
tcpListener, tcpErr := net.Listen("tcp", fmt.Sprintf(":%d", localPort))
if tcpErr != nil { tcpListener, tcpErr = net.Listen("tcp", ":0") }
if tcpErr == nil {
    se.SetICETCPMux(ice.NewTCPMuxDefault(ice.TCPMuxParams{
        Listener: tcpListener, ReadBufferSize: 65536,
    }))
    se.SetNetworkTypes([]pionwebrtc.NetworkType{
        pionwebrtc.NetworkTypeUDP4, pionwebrtc.NetworkTypeTCP4,
    })
}
```
Both server AND client use newPeerConnection → one patch covers both.

## 2. golib/api.go — relay-addr in serverConfig + derive logic
Added `RelayAddr string json:"relayAddr,omitempty"` to serverConfig struct.
Changed relay block to: if cfg.RelayAddr != "" use it, else derive from signaling URL.

## 3. natproxy-cli/cmd/serve.go — CLI flag
```go
f.String("relay-addr", "", "Explicit relay host:port ...")
viper.BindPFlag("server.relay_addr", f.Lookup("relay-addr"))
// and RelayAddr: viper.GetString("server.relay_addr"), in config build
```

## 4. natproxy-cli/internal/types/server_config.go
Added `RelayAddr string json:"relayAddr,omitempty"` field.

## 5. natproxy-cli/internal/orchestrator/server.go (x2 blocks)
Same relay-addr override logic as api.go.

---
Build note: gomobile/go build MUST use -ldflags="-checklinkname=0"
