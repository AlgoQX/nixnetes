// Package learnerpreview is detached research for a future opt-in local TCP
// preview. It grants no permissions and runs no client, command or listener.
// The currently exported learner token and runtime role remain unchanged.
package learnerpreview

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const Namespace = "nixnetes-learner"
const HelperAccount = "learner-preview-helper"

// Rule represents a candidate separate helper Role rule only. It is never
// installed. No ClusterRole/Binding or API access helper is provided.
type Rule struct {
	APIGroups []string
	Resources []string
	Verbs     []string
}

func CandidateHelperRules(runtime string) ([]Rule, error) {
	switch runtime {
	case "1.35.10+k3s1", "1.36.6+k3s1":
		// GET upgrades and POST connects; Kubernetes 1.35's WebSocket
		// upgrade additionally authorizes create. No other resources.
		return []Rule{
			{[]string{""}, []string{"pods"}, []string{"get"}},
			{[]string{""}, []string{"pods/portforward"}, []string{"get", "create"}},
		}, nil
	default:
		return nil, errors.New("unreviewed Kubernetes runtime")
	}
}

var label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validPod(v string) bool {
	if len(v) == 0 || len(v) > 253 {
		return false
	}
	for _, part := range strings.Split(v, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}
func port(v string, min int) (int, error) {
	if len(v) == 0 || len(v) > 5 || (len(v) > 1 && v[0] == '0') {
		return 0, errors.New("invalid canonical port")
	}
	for _, c := range v {
		if c < '0' || c > '9' {
			return 0, errors.New("invalid numeric port")
		}
	}
	n, e := strconv.Atoi(v)
	if e != nil || n < min || n > 65535 {
		return 0, errors.New("port outside allowed range")
	}
	return n, nil
}

// CandidateArgs accepts exactly <pod-name> <local>:<remote>, fixed namespace
// and loopback binding. It is client-side accident prevention, NOT a server
// authorization rule. An exported token with port-forward rights can be
// used by another client with a different bind address. The caller must
// independently verify target pod and lifecycle before use. No invocation.
func CandidateArgs(runtime string, user []string, apiPort, demoPort int) ([]string, error) {
	if _, e := CandidateHelperRules(runtime); e != nil {
		return nil, e
	}
	if apiPort < 1024 || apiPort > 65535 || demoPort < 1024 || demoPort > 65535 || apiPort == demoPort {
		return nil, errors.New("invalid recorded cluster ports")
	}
	if len(user) != 2 || !validPod(user[0]) {
		return nil, errors.New("expected exact pod name and one numeric port pair")
	}
	pair := strings.Split(user[1], ":")
	if len(pair) != 2 {
		return nil, errors.New("expected local:remote TCP ports")
	}
	local, e := port(pair[0], 1024)
	if e != nil {
		return nil, e
	}
	remote, e := port(pair[1], 1)
	if e != nil {
		return nil, e
	}
	if local == apiPort || local == demoPort {
		return nil, errors.New("recorded cluster port reserved")
	}
	return []string{"port-forward", "--namespace=" + Namespace, "--address=127.0.0.1", "pod/" + user[0], fmt.Sprintf("%d:%d", local, remote)}, nil
}
