// Package config describes the three nodes of the DDBMS and identifies which
// one the current process is.
package config

// Config is the configuration of the current process.
type Config struct {
	Self NodeID            // the node this process runs
	URLs map[NodeID]string // base URL of every node's web app
	Port string            // port the web app listens on
	DB   DBConfig          // connection settings for Self's database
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
