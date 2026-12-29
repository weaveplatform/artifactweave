package app

import (
	"testing"
)

// The routes of a repository's signing key pairs, {repoName} and {keyName}
// as the spec names them.
const (
	repoKeyPairsRoute     = "/artifactory/api/v2/repositories/{repoName}/keyPairs"
	setRepoKeyRoute       = "POST " + repoKeyPairsRoute
	setPrimaryRoute       = "POST " + repoKeyPairsRoute + "/primary"
	setSecondaryRoute     = "POST " + repoKeyPairsRoute + "/secondary"
	promoteSecondaryRoute = "POST " + repoKeyPairsRoute + "/promote"
	delPrimaryRoute       = "DELETE " + repoKeyPairsRoute + "/primary"
	delSecondaryRoute     = "DELETE " + repoKeyPairsRoute + "/secondary"
	delRepoKeyRoute       = "DELETE " + repoKeyPairsRoute + "/{keyName}"
	getPrimaryRoute       = "GET " + repoKeyPairsRoute + "/primary/public"
	getSecondaryRoute     = "GET " + repoKeyPairsRoute + "/secondary/public"
)

// repositoryKeyPairStatusRows are the nine operations' answers (#2769) on
// signed-local, which names kp-used as its primary pair. The rows run in
// order and leave it as they found it, for keypairStatusRows, which must
// come after them because it deletes kp-used.
func repositoryKeyPairStatusRows() []statusCase {
	const (
		signed  = "/artifactory/api/v2/repositories/signed-local/keyPairs"
		missing = "/artifactory/api/v2/repositories/missing/keyPairs"
		used    = "text/plain:kp-used"
		absent  = "text/plain:kp-absent"
	)
	var rows []statusCase
	// Every operation refuses the same callers, whether or not the
	// repository exists.
	for _, op := range []struct{ route, suffix, body string }{
		{setRepoKeyRoute, "", used},
		{setPrimaryRoute, "/primary", used},
		{setSecondaryRoute, "/secondary", used},
		{promoteSecondaryRoute, "/promote", ""},
		{delPrimaryRoute, "/primary", ""},
		{delSecondaryRoute, "/secondary", ""},
		{delRepoKeyRoute, "/kp-used", ""},
		{getPrimaryRoute, "/primary/public", ""},
		{getSecondaryRoute, "/secondary/public", ""},
	} {
		for _, base := range []string{signed, missing} {
			rows = append(rows,
				statusCase{op.route, base + op.suffix, "user", op.body, 403},
				statusCase{op.route, base + op.suffix, "anonymous", op.body, 401},
				statusCase{op.route, base + op.suffix, "", op.body, 401},
			)
		}
	}
	return append(rows, []statusCase{
		{getPrimaryRoute, signed + "/primary/public", "admin", "", 200},
		{getPrimaryRoute, missing + "/primary/public", "admin", "", 404},
		{getSecondaryRoute, signed + "/secondary/public", "admin", "", 404},
		{getSecondaryRoute, missing + "/secondary/public", "admin", "", 404},

		{promoteSecondaryRoute, signed + "/promote", "admin", "", 400},
		{promoteSecondaryRoute, missing + "/promote", "admin", "", 404},
		{setSecondaryRoute, signed + "/secondary", "admin", used, 200},
		{setSecondaryRoute, signed + "/secondary", "admin", absent, 400},
		{setSecondaryRoute, signed + "/secondary", "admin", "", 400},
		{setSecondaryRoute, missing + "/secondary", "admin", used, 400},
		{getSecondaryRoute, signed + "/secondary/public", "admin", "", 200},
		{promoteSecondaryRoute, signed + "/promote", "admin", "", 200},

		{delPrimaryRoute, signed + "/primary", "admin", "", 200},
		{delPrimaryRoute, signed + "/primary", "admin", "", 404},
		{delPrimaryRoute, missing + "/primary", "admin", "", 404},
		{getPrimaryRoute, signed + "/primary/public", "admin", "", 404},
		{delSecondaryRoute, signed + "/secondary", "admin", "", 404},
		{setSecondaryRoute, signed + "/secondary", "admin", used, 200},
		{delSecondaryRoute, signed + "/secondary", "admin", "", 200},
		{delSecondaryRoute, missing + "/secondary", "admin", "", 404},

		{setRepoKeyRoute, signed, "admin", used, 200},
		{setRepoKeyRoute, signed, "admin", absent, 400},
		{setRepoKeyRoute, signed, "admin", "", 400},
		{setRepoKeyRoute, missing, "admin", used, 400},
		{delRepoKeyRoute, signed + "/kp-used", "admin", "", 200},
		{delRepoKeyRoute, signed + "/kp-used", "admin", "", 404},
		{delRepoKeyRoute, missing + "/kp-used", "admin", "", 404},

		{setPrimaryRoute, signed + "/primary", "admin", absent, 400},
		{setPrimaryRoute, signed + "/primary", "admin", "", 400},
		{setPrimaryRoute, missing + "/primary", "admin", used, 400},
		{setPrimaryRoute, signed + "/primary", "admin", used, 200},
	}...)
}

// repositoryKeyPairMatrix: the seven writes are the administrators', each
// on its own r-{p}, and a download is anyone's who reads the repository.
func repositoryKeyPairMatrix() []matrixRow {
	const (
		mine = "/artifactory/api/v2/repositories/r-{p}/keyPairs"
		libs = "/artifactory/api/v2/repositories/libs-local/keyPairs"
		used = "text/plain:kp-used"
	)
	both := func(t *testing.T, f *matrixFixture, p string) {
		t.Helper()
		namesKeyPairs(t, f, "r-"+p)
	}
	readable := func(t *testing.T, f *matrixFixture, _ string) {
		t.Helper()
		namesKeyPairs(t, f, "libs-local")
	}
	return []matrixRow{
		row(setRepoKeyRoute, mine, used, administrators, 200),
		row(setPrimaryRoute, mine+"/primary", used, administrators, 200),
		row(setSecondaryRoute, mine+"/secondary", used, administrators, 200),
		row(promoteSecondaryRoute, mine+"/promote", "", administrators, 200).seeding(both),
		row(delPrimaryRoute, mine+"/primary", "", administrators, 200).seeding(both),
		row(delSecondaryRoute, mine+"/secondary", "", administrators, 200).seeding(both),
		row(delRepoKeyRoute, mine+"/kp-used", "", administrators, 200).seeding(both),
		row(getPrimaryRoute, libs+"/primary/public", "", sees("libs-local"), 200).seeding(readable),
		row(getSecondaryRoute, libs+"/secondary/public", "", sees("libs-local"), 200).seeding(readable),
	}
}

// namesKeyPairs makes kp-used both key pairs of the repository key.
func namesKeyPairs(t *testing.T, f *matrixFixture, key string) {
	t.Helper()
	c, err := f.db.Repos().Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	c.PrimaryKeyPairRef, c.SecondaryKeyPairRef = "kp-used", "kp-used"
	if err := f.db.Repos().Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}
