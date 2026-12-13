package links

import "net/netip"

// EndpointIPs holds the declared IPv4 and IPv6 prefixes for a link endpoint.
type EndpointIPs struct {
	IPv4 netip.Prefix
	IPv6 netip.Prefix
}

// ExtractDeclaredEndpointIPs extracts declared IPv4/IPv6 prefixes per node and interface
// from raw link definitions (for example, from a persisted LabState topology).
func ExtractDeclaredEndpointIPs(linkDefs []*LinkDefinition) map[string]map[string]EndpointIPs {
	res := make(map[string]map[string]EndpointIPs)

	for _, ld := range linkDefs {
		if ld == nil || ld.Link == nil {
			continue
		}

		raw := ld.Link
		if brief, ok := raw.(*LinkBriefRaw); ok {
			converted, err := brief.ToTypeSpecificRawLink()
			if err != nil {
				continue
			}
			raw = converted
		}

		eps, _ := (&LinkDefinition{Link: raw}).netemEndpoints()
		for _, ep := range eps {
			if ep == nil || ep.Node == "" || ep.Iface == "" {
				continue
			}

			var ips EndpointIPs
			if ep.IPv4 != "" {
				if p, err := netip.ParsePrefix(ep.IPv4); err == nil && p.Addr().Is4() {
					ips.IPv4 = p
				}
			}
			if ep.IPv6 != "" {
				if p, err := netip.ParsePrefix(ep.IPv6); err == nil && p.Addr().Is6() {
					ips.IPv6 = p
				}
			}

			if !ips.IPv4.IsValid() && !ips.IPv6.IsValid() {
				continue
			}

			if res[ep.Node] == nil {
				res[ep.Node] = make(map[string]EndpointIPs)
			}
			res[ep.Node][ep.Iface] = ips
		}
	}

	return res
}
