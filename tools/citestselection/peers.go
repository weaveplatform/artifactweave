package main

import "strings"

// peerRoots are the trees whose change selects the multi-instance lane
// (acceptance-peers, acceptance-peers-distribution and acceptance-peers-restore): the scenarios and their harness, the federation
// module and its server suite, and the access module, whose identity feed,
// token keys and apply contract the Access Federation scenarios carry
// across instances (P14 QUA-01), and the releases module, whose
// distribution runs from a source to its edges (P15). Each is shared or unmapped for the format
// selector, so a change
// under them also selects full today; the rule keeps the lane routed if a
// narrower profile ever takes them.
var peerRoots = []string{
	"test/peers/", "internal/federation/", "test/server/federation/", "internal/access/", "internal/releases/",
}

// peersLane reports whether the run selects the three peer jobs: every full
// run, and any other code run that changes a peer root. A documentation run
// never does, so a README under test/peers stays on the docs profile.
func (p plan) peersLane() bool {
	switch p.profile {
	case "full":
		return true
	case "docs":
		return false
	}
	for _, c := range p.changes {
		if peerPath(c.path) || peerPath(c.old) {
			return true
		}
	}
	return false
}

func (p plan) peersReason() string {
	switch {
	case p.profile == "full":
		return "full qualification"
	case p.peersLane():
		return "multi-instance harness, federation, access or releases module changed"
	default:
		return "no multi-instance input changed"
	}
}

func peerPath(file string) bool {
	for _, root := range peerRoots {
		if strings.HasPrefix(file, root) {
			return true
		}
	}
	return false
}
