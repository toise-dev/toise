package model

import (
	"net"
	"strings"
)

// HostNameKey reduces a host name to the form a short and a full spelling of
// one machine share, so "web01" and "WEB01.example.net." meet. An address is
// not a name and yields no key: machines behind one NAT would all collide.
// Nor is localhost, which every unnamed machine reports.
func HostNameKey(name string) string {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	if name == "" || net.ParseIP(name) != nil {
		return ""
	}
	short, _, _ := strings.Cut(name, ".")
	if short == "localhost" {
		return ""
	}
	return short
}
