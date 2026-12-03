// See ADR-0060.
package chrometls

import (
	"context"
	_ "embed"
	"net"

	utls "github.com/refraction-networking/utls"
)

//go:embed profile.bin
var profile []byte

func Handshake(ctx context.Context, conn net.Conn, host string, protos []string, insecure bool) (net.Conn, string, error) {
	spec, err := profileSpec(host, protos)
	if err != nil {
		return nil, "", err
	}
	uconn := utls.UClient(conn, &utls.Config{
		ServerName:         host,
		InsecureSkipVerify: insecure,
		NextProtos:         protos,
	}, utls.HelloCustom)
	if err := uconn.ApplyPreset(spec); err != nil {
		return nil, "", err
	}
	if err := uconn.HandshakeContext(ctx); err != nil {
		return nil, "", err
	}
	return uconn, uconn.ConnectionState().NegotiatedProtocol, nil
}

func profileSpec(host string, protos []string) (*utls.ClientHelloSpec, error) {
	spec, err := (&utls.Fingerprinter{AllowBluntMimicry: true}).RawClientHello(profile)
	if err != nil {
		return nil, err
	}
	for _, ext := range spec.Extensions {
		switch e := ext.(type) {
		case *utls.SNIExtension:
			e.ServerName = host
		case *utls.ALPNExtension:
			e.AlpnProtocols = append([]string(nil), protos...)
		}
	}
	spec.Extensions = utls.ShuffleChromeTLSExtensions(spec.Extensions)
	return spec, nil
}
