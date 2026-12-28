# Tests for agent-evidence.rego. Run them with:
# opa test examples/rego/agent-evidence.rego examples/rego/agent-evidence_test.rego
package glassops_agents_test

import rego.v1

import data.glassops

prod_facts(more) := {"facts": object.union({"target.tier": "prod", "permit.kind": "deploy"}, more)}

test_complete_evidence_of_people_passes if {
	count(glassops.deny) == 0 with input as prod_facts({"change.agent_evidence": "complete", "change.agent_authored": false})
}

test_an_agent_denies if {
	denials := glassops.deny with input as prod_facts({"change.agent_evidence": "complete", "change.agent_authored": true, "ci.labels": ["other"]})
	{d.rule | some d in denials} == {"agent_change_needs_label"}
}

test_an_agent_with_the_label_passes if {
	count(glassops.deny) == 0 with input as prod_facts({"change.agent_evidence": "complete", "change.agent_authored": true, "ci.labels": ["agent-reviewed"]})
}

test_incomplete_evidence_denies if {
	count(glassops.deny) == 1 with input as prod_facts({"change.agent_evidence": "incomplete", "change.agent_authored": false})
}

test_absent_facts_deny if {
	count(glassops.deny) == 1 with input as prod_facts({})
}

test_other_tiers_and_kinds_pass if {
	count(glassops.deny) == 0 with input as {"facts": {"target.tier": "uat", "permit.kind": "deploy"}}
	count(glassops.deny) == 0 with input as {"facts": {"target.tier": "prod", "permit.kind": "operations"}}
}
