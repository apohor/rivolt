package api

import "testing"

func TestEffectiveVersion(t *testing.T) {
	const stamp = "v0.35.0-dev.24+sha-6dc87c0"
	for _, c := range []struct {
		name, build, pod, want string
	}{
		// prod: a retag of a main build; the deployed release tag is the truth
		{"prod release tag", stamp, "0.34.0", "0.34.0"},
		{"prod v-prefixed", stamp, "v0.34.0", "v0.34.0"},
		{"prod rc", stamp, "0.35.0-rc.1", "0.35.0-rc.1"},
		{"trailing newline from the downward API", stamp, "0.34.0\n", "0.34.0"},
		// preview: image tag is a commit; the build's stamp is more useful
		{"preview sha tag", stamp, "sha-6dc87c0", stamp},
		{"branch tag", stamp, "main", stamp},
		{"latest tag", stamp, "latest", stamp},
		// a notes-only commit's image is its parent's retagged: the stamp names the deployed commit
		{"reused image, sha tag of another commit", stamp, "sha-aaaaaaa", "v0.35.0-dev.24+sha-aaaaaaa"},
		{"reused image, stamp without a sha", "v0.35.0-dev.24", "sha-aaaaaaa", "v0.35.0-dev.24"},
		// no stamp: any podinfo tag beats "dev"
		{"unstamped build, sha tag", "dev", "sha-6dc87c0", "sha-6dc87c0"},
		{"empty build, sha tag", "", "sha-6dc87c0", "sha-6dc87c0"},
		// no podinfo (raw docker run / local dev): the stamp
		{"no podinfo", stamp, "", stamp},
		{"no podinfo, unstamped", "dev", "", "dev"},
		{"whitespace-only podinfo", stamp, " \n", stamp},
		// CI's devtag image X.Y.Z-dev.N is release-shaped: reported as is
		{"devtag", stamp, "0.35.0-dev.24", "0.35.0-dev.24"},
		// the X.Y alias is not (bump-prod never writes it)
		{"minor alias", stamp, "0.34", stamp},
		// look-alikes are not release tags
		{"four-part numbers", stamp, "1.2.3.4", stamp},
		{"semver-ish word", stamp, "v1.2", stamp},
	} {
		if got := effectiveVersion(c.build, c.pod); got != c.want {
			t.Errorf("%s: effectiveVersion(%q, %q) = %q, want %q", c.name, c.build, c.pod, got, c.want)
		}
	}
}
