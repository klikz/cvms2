module cvms/client

go 1.26.0

require (
	cvms/shared v0.0.0
	github.com/go-chi/chi/v5 v5.5.0
	github.com/gorilla/websocket v1.5.3
	golang.org/x/crypto v0.59.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/bluenviron/mediacommon/v2 v2.10.1 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/pion/logging v0.2.4 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/rtcp v1.2.20 // indirect
	github.com/pion/rtp v1.10.6 // indirect
	github.com/pion/sdp/v3 v3.0.20 // indirect
	github.com/pion/srtp/v3 v3.1.3 // indirect
	github.com/pion/transport/v5 v5.1.1 // indirect
	golang.org/x/net v0.63.0 // indirect
)

require (
	github.com/bluenviron/gortsplib/v5 v5.7.1
	github.com/kardianos/service v1.3.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

replace cvms/shared => ../shared
