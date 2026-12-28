# Asks for a label on a prod deploy that shows the work of a coding agent, or whose evidence is not
# complete. Needs policy.agents.evidence: true. Without it the facts are absent and this denies.
package glassops

import rego.v1

people_only if {
	input.facts["change.agent_evidence"] == "complete"
	input.facts["change.agent_authored"] == false
}

deny contains {"rule": "agent_change_needs_label", "detail": "a change with agent work, or with incomplete evidence, needs the agent-reviewed label on prod"} if {
	input.facts["target.tier"] == "prod"
	input.facts["permit.kind"] == "deploy"
	not people_only
	not "agent-reviewed" in object.get(input.facts, "ci.labels", [])
}
