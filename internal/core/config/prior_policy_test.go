package config

import "testing"

func TestPriorPolicyParse(t *testing.T) {
	c, err := Parse([]byte("version: 1\npolicy:\n  prior_policy: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Policy.PriorPolicy {
		t.Fatal("prior_policy: true was not read")
	}
	c, err = Parse([]byte("version: 1\npolicy:\n  prior_policy: false\n"))
	if err != nil || c.Policy.PriorPolicy {
		t.Fatalf("prior_policy: false gave %v, %v", c, err)
	}
	c, err = Parse([]byte("version: 1\n"))
	if err != nil || c.Policy.PriorPolicy {
		t.Fatalf("the default is not false: %v, %v", c, err)
	}
	for _, bad := range []string{"\"yes\"", "1", "[true]"} {
		if _, err := Parse([]byte("version: 1\npolicy:\n  prior_policy: " + bad + "\n")); err == nil {
			t.Errorf("prior_policy: %s was accepted", bad)
		}
	}
}
