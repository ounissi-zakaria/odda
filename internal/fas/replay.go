package fas

import (
	"net"
	"strconv"

	"github.com/ounissi-zakaria/odda/internal/request"
)

func authority(t request.Target) string {
	if (t.Scheme == "https" && t.Port == 443) || (t.Scheme == "http" && t.Port == 80) || t.Port == 0 {
		return t.Host
	}
	return net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
}

func baseURL(t request.Target) string { return t.Scheme + "://" + authority(t) }
