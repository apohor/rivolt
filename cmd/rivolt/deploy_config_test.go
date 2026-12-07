package main

import (
	"errors"
	"testing"
)

func TestDeployConfigReport(t *testing.T) {
	env := map[string]string{"RIVOLT_SITE": " cloud ", "RIVOLT_POD_ID": ""}
	getenv := func(k string) string { return env[k] }
	host := func() (string, error) { return "rivolt-api-7c9", nil }
	rep := deployConfigReport(getenv, []string{"RIVOLT_SITE=cloud", "RIVOLT_KEK=k"}, host, rolePlan{Role: roleAPI, DemoOnly: true}, "v1.2.3")
	if rep.Pod != "rivolt-api-7c9" || rep.Site != "cloud" || rep.Role != "api" || rep.Version != "v1.2.3" || !rep.Demo || rep.AdminOnly {
		t.Fatalf("report %+v", rep)
	}
	if len(rep.Vars) != 2 || rep.Vars[0].Name != "RIVOLT_KEK" || rep.Vars[0].Value != nil || rep.Vars[1].Value == nil {
		t.Fatalf("vars %+v", rep.Vars)
	}
	env["RIVOLT_POD_ID"] = "pod-from-downward-api"
	if rep := deployConfigReport(getenv, nil, host, rolePlan{Role: roleAll, AdminOnly: true}, "dev"); rep.Pod != "pod-from-downward-api" || !rep.AdminOnly || rep.Demo {
		t.Fatalf("pod id from RIVOLT_POD_ID: %+v", rep)
	}
	env["RIVOLT_POD_ID"] = ""
	if rep := deployConfigReport(getenv, nil, func() (string, error) { return "", errors.New("no host") }, rolePlan{Role: roleAll}, "dev"); rep.Pod != "" {
		t.Fatalf("no pod name: %+v", rep)
	}
}
