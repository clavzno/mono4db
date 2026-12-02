// Package config describes the three nodes of the DDBMS and identifies which one
// the current process is.
//
// # Nodes
//
// The same program runs on every node; only its environment differs.
//
//	site1  C  central node, holds every row
//	site2  A  leaf, holds rows with station_code <  s0
//	site3  B  leaf, holds rows with station_code >= s0
//
// # Configuration
//
// Load reads SITE_ID (which node this is), CENTRAL_SITE_URL, LEAF1_SITE_URL and
// LEAF2_SITE_URL (where the web apps are), and the DB_* settings of this node's
// own database. A node never gets the settings of another node's database.
//
// s0 is not configuration: it is computed from the data during initial
// fragmentation and stored in each database (see package fragmentation).
package config

// Config is the configuration of the current process.
type Config struct {
	Self NodeID
	URLs map[NodeID]string
	Port string
	DB   DBConfig
}

// DBConfig holds the connection settings for a node's own database.
type DBConfig struct {
	Host     string
	Port     string
	Name     string
	User     string
	Password string
}

// Peers returns every node except Self, in the order C, A, B.
func (c *Config) Peers() []NodeID {
	peers := make([]NodeID, 0, len(AllNodes)-1)
	for _, id := range AllNodes {
		if id != c.Self {
			peers = append(peers, id)
		}
	}
	return peers
}
