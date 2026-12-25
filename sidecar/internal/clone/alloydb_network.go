package clone

import "fmt"

type alloyDBClusterNetwork struct {
	Network          string `json:"network"`
	AllocatedIPRange string `json:"allocatedIpRange,omitempty"`
}

// Private services access (including legacy network) and Private Service
// Connect are mutually exclusive. Never fall back to a default network.
func (c alloyDBCluster) checkNetwork() error {
	vpc := c.NetworkConfig.Network
	hasVPC := !blank(vpc) || !blank(c.Network)
	if c.PSCConfig.Enabled && (hasVPC || !blank(c.NetworkConfig.AllocatedIPRange)) {
		return fmt.Errorf("%w: cluster %s mixes PSC and private services access",
			ErrNotAlloyDBCluster, c.Name)
	}
	if !c.PSCConfig.Enabled && !hasVPC {
		return fmt.Errorf("%w: cluster %s names no network to restore into",
			ErrNotAlloyDBCluster, c.Name)
	}
	return nil
}

type alloyDBInstanceNetwork struct {
	EnablePublicIP             bool   `json:"enablePublicIp,omitempty"`
	EnableOutboundPublicIP     bool   `json:"enableOutboundPublicIp,omitempty"`
	AllocatedIPRangeOverride   string `json:"allocatedIpRangeOverride,omitempty"`
	AuthorizedExternalNetworks []struct {
		CIDRRange string `json:"cidrRange"`
	} `json:"authorizedExternalNetworks,omitempty"`
}

type alloyDBClientConfig struct {
	RequireConnectors bool `json:"requireConnectors,omitempty"`
	SSLConfig         *struct {
		SSLMode  string `json:"sslMode,omitempty"`
		CASource string `json:"caSource,omitempty"`
	} `json:"sslConfig,omitempty"`
}

func (in alloyDBInstance) setConnectionPolicy(body map[string]any) {
	// Direct-IP rehearsals need no Data API. Omitting this field would
	// allow Google internal services even when the source refused them.
	body["dataApiAccess"] = "DISABLED"
	if in.ClientConnectionConfig != nil {
		body["clientConnectionConfig"] = in.ClientConnectionConfig
	}
	n := in.NetworkConfig
	// AlloyDB requires complexity for either public IP direction. Avoid
	// replaying unrelated flags or granting any additional network access.
	public := n.EnablePublicIP || n.EnableOutboundPublicIP
	if public {
		body["databaseFlags"] = map[string]string{"password.enforce_complexity": "on"}
	}
	if public || n.AllocatedIPRangeOverride != "" || len(n.AuthorizedExternalNetworks) > 0 {
		body["networkConfig"] = n
	}
}
