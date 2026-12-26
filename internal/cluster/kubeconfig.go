package cluster

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
)

type kubeUser struct {
	Certificate string `json:"client-certificate-data"`
	Key         string `json:"client-key-data"`
}
type kubeCluster struct {
	Server string `json:"server"`
	CA     string `json:"certificate-authority-data"`
}
type namedUser struct {
	Name string   `json:"name"`
	User kubeUser `json:"user"`
}
type namedCluster struct {
	Name    string      `json:"name"`
	Cluster kubeCluster `json:"cluster"`
}
type namedContext struct {
	Name    string `json:"name"`
	Context struct {
		Cluster string `json:"cluster"`
		User    string `json:"user"`
	} `json:"context"`
}
type config struct {
	Kind       string         `json:"kind"`
	APIVersion string         `json:"apiVersion"`
	Clusters   []namedCluster `json:"clusters"`
	Users      []namedUser    `json:"users"`
	Contexts   []namedContext `json:"contexts"`
	Current    string         `json:"current-context"`
}

// Reconstruct from whitelisted fields. Never give kubectl untrusted guest exec plugins,
// filesystem references, proxy URLs, auth providers or arbitrary destinations.
func sanitizeKubeconfig(raw []byte, port int) ([]byte, error) {
	var c config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, errors.New("invalid guest kubeconfig JSON")
	}
	if c.Kind != "Config" || c.APIVersion != "v1" || len(c.Clusters) != 1 || len(c.Users) != 1 || len(c.Contexts) != 1 || c.Current != c.Contexts[0].Name || c.Contexts[0].Context.Cluster != c.Clusters[0].Name || c.Contexts[0].Context.User != c.Users[0].Name {
		return nil, errors.New("unexpected guest kubeconfig structure")
	}
	cl := c.Clusters[0].Cluster
	u := c.Users[0].User
	if cl.Server != "https://127.0.0.1:"+strconv.Itoa(port) && cl.Server != "https://localhost:"+strconv.Itoa(port) {
		return nil, errors.New("unexpected guest API endpoint")
	}
	ca, e := base64.StdEncoding.DecodeString(cl.CA)
	if e != nil || len(ca) > 65536 {
		return nil, errors.New("invalid cluster CA")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid cluster CA")
	}
	cert, e := base64.StdEncoding.DecodeString(u.Certificate)
	if e != nil || len(cert) > 65536 {
		return nil, errors.New("invalid client certificate")
	}
	key, e := base64.StdEncoding.DecodeString(u.Key)
	if e != nil || len(key) > 65536 {
		return nil, errors.New("invalid client key")
	}
	if _, e = tls.X509KeyPair(cert, key); e != nil {
		return nil, errors.New("invalid client certificate/key pair")
	}
	c.Clusters[0].Cluster.Server = "https://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	return json.MarshalIndent(c, "", "  ")
}
func (l *location) exportKubeconfig(s *State) error {
	b, e := secureRead(filepath.Join(l.dir, "guest-kubeconfig.json"), 262144)
	if e != nil {
		return e
	}
	safe, e := sanitizeKubeconfig(b, s.APIPort)
	if e != nil {
		return e
	}
	return writePrivate(l.path("kubeconfig.json"), safe)
}
func (l *location) clientArgs(s *State, args ...string) []string {
	return append([]string{"kubectl", "--kubeconfig", l.path("kubeconfig.json"), "--request-timeout=5s"}, args...)
}
func validateKubectlArgs(args []string) error {
	if len(args) == 0 {
		return errors.New("provide kubectl arguments after --")
	}
	if args[0] == "config" {
		return errors.New("kubectl config is disabled; use the explicit project kubeconfig directly if desired")
	}
	for _, a := range args {
		for _, flag := range []string{"--kubeconfig", "--server", "--context", "--cluster", "--user", "--token", "--certificate-authority", "--client-certificate", "--client-key", "--insecure-skip-tls-verify", "--tls-server-name", "--proxy-url", "--request-timeout"} {
			if a == flag || len(a) > len(flag) && a[:len(flag)+1] == flag+"=" {
				return fmt.Errorf("%s override is not allowed", flag)
			}
		}
		if a == "-s" || len(a) > 2 && a[:2] == "-s" {
			return errors.New("server override is not allowed")
		}
	}
	return nil
}
