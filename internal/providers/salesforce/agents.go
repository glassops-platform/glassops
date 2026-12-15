package salesforce

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/glassops-platform/glassops/internal/providers"
)

// Agent metadata types. A classic agent is a Bot with one BotVersion, the planner bundle the
// version names, the topics (GenAiPlugin) the planner names and the actions (GenAiFunction)
// the topics name. Its tests are AiEvaluationDefinition files whose subject is the bot.
const (
	typeBot       = "Bot"
	typeBotVer    = "BotVersion"
	typePlanner   = "GenAiPlannerBundle"
	typeTopic     = "GenAiPlugin"
	typeFunction  = "GenAiFunction"
	typeAgentTest = "AiEvaluationDefinition"
)

// agentTypes are the types a serving agent is made of. plan warns about one no configured agent
// claims, and never deletes one while it releases agents. Tests are not among them, because a
// test serves nothing. A configured agent's test is still part of its set, so a changed test
// releases a new version too: the test names the versioned topics and actions, and only the
// plan's rewritten copy of it can.
var agentTypes = map[string]bool{typeBot: true, typeBotVer: true, typePlanner: true, typeTopic: true, typeFunction: true}

// Plan layout of the agent copies, under the plan dir.
const (
	planAgentsDir      = "agents"
	planAgentsList     = "agents/agents.json"
	planAgentsManifest = "agents/package.xml"
)

// agentUserPlaceholder stands in for the agent user's username in the plan's copy of the Bot.
// validate and deploy write the real username into a temporary copy, so it is in no plan file.
const agentUserPlaceholder = "glassops.agent.user@placeholder.invalid"

// maxAPINameLen is the longest API name Salesforce allows for these types.
const maxAPINameLen = 80

// Source file suffixes.
const (
	botSuffix       = ".bot-meta.xml"
	botVerSuffix    = ".botVersion-meta.xml"
	plannerSuffix   = ".genAiPlannerBundle"
	topicSuffix     = ".genAiPlugin-meta.xml"
	functionSuffix  = ".genAiFunction-meta.xml"
	agentTestSuffix = ".aiEvaluationDefinition-meta.xml"
	authoringSuffix = ".bundle-meta.xml"
)

// agentSource indexes the agent files in the package directories by API name. Folders are
// absolute paths: a Bot's folder holds its versions, a planner's and a function's folder hold
// all of their files.
type agentSource struct {
	bots      map[string]string // folder
	planners  map[string]string // folder
	topics    map[string]string // file
	functions map[string]string // folder
	tests     map[string]string // file
	authoring map[string]bool   // Agent Script authoring bundles, by bundle name
}

// indexAgentSource reads the package directories once. Two source files for one name are an
// error, because plan could not tell which one is the agent's.
func indexAgentSource(dir string) (*agentSource, error) {
	src := &agentSource{
		bots: map[string]string{}, planners: map[string]string{}, topics: map[string]string{},
		functions: map[string]string{}, tests: map[string]string{}, authoring: map[string]bool{},
	}
	var dups []string
	put := func(m map[string]string, typ, name, path string) {
		if old, ok := m[name]; ok && old != path {
			dups = append(dups, typ+" "+name)
			return
		}
		m[name] = path
	}
	err := walkPackageDirs(dir, func(path string) {
		base := filepath.Base(path)
		parent := filepath.Dir(path)
		switch {
		case strings.HasSuffix(base, botSuffix):
			put(src.bots, typeBot, strings.TrimSuffix(base, botSuffix), parent)
		case strings.HasSuffix(base, plannerSuffix):
			put(src.planners, typePlanner, strings.TrimSuffix(base, plannerSuffix), parent)
		case strings.HasSuffix(base, topicSuffix):
			put(src.topics, typeTopic, strings.TrimSuffix(base, topicSuffix), path)
		case strings.HasSuffix(base, functionSuffix):
			put(src.functions, typeFunction, strings.TrimSuffix(base, functionSuffix), parent)
		case strings.HasSuffix(base, agentTestSuffix):
			put(src.tests, typeAgentTest, strings.TrimSuffix(base, agentTestSuffix), path)
		case strings.HasSuffix(base, authoringSuffix) && filepath.Base(filepath.Dir(parent)) == "aiAuthoringBundles":
			src.authoring[strings.TrimSuffix(base, authoringSuffix)] = true
		}
	})
	if err != nil {
		return nil, err
	}
	if len(dups) > 0 {
		sort.Strings(dups)
		return nil, fmt.Errorf("salesforce: these agent components have more than one source file: %s", strings.Join(dups, ", "))
	}
	return src, nil
}

// agentSet is one agent's components as they are in the source.
type agentSet struct {
	bot         string
	botDir      string
	versionFile string
	// version is the BotVersion's API name in the source, such as v1.
	version   string
	planners  []string
	topics    []string
	functions []string
	tests     []string
}

// members are the set's manifest members, as Type:Name.
func (s agentSet) members() map[string]bool {
	m := map[string]bool{typeBot + ":" + s.bot: true, typeBotVer + ":" + s.bot + "." + s.version: true}
	for _, n := range s.planners {
		m[typePlanner+":"+n] = true
	}
	for _, n := range s.topics {
		m[typeTopic+":"+n] = true
	}
	for _, n := range s.functions {
		m[typeFunction+":"+n] = true
	}
	for _, n := range s.tests {
		m[typeAgentTest+":"+n] = true
	}
	return m
}

// owns reports whether the manifest member typ:name is part of the set. Every BotVersion of
// the bot counts, whatever its name.
func (s agentSet) owns(typ, name string, members map[string]bool) bool {
	if typ == typeBotVer && strings.HasPrefix(name, s.bot+".") {
		return true
	}
	return members[typ+":"+name]
}

// findAgentSet works out bot's set from the source. The set holds only components whose
// source is in the project: a topic or action the platform provides keeps its name and is not
// copied.
func findAgentSet(src *agentSource, bot string) (agentSet, error) {
	set := agentSet{bot: bot}
	botDir, ok := src.bots[bot]
	if !ok {
		return set, fmt.Errorf("salesforce: agent %s is configured, but no %s%s is in the package directories", bot, bot, botSuffix)
	}
	set.botDir = botDir
	if src.authoring[bot] {
		return set, fmt.Errorf("salesforce: agent %s is an Agent Script agent (aiAuthoringBundles/%s), and only classic agents can be released as a new version", bot, bot)
	}
	botXML, err := os.ReadFile(filepath.Join(botDir, bot+botSuffix))
	if err != nil {
		return set, fmt.Errorf("salesforce: read agent %s: %w", bot, err)
	}
	if v, _ := elementValue(botXML, "agentDSLEnabled"); v == "true" {
		return set, fmt.Errorf("salesforce: agent %s has agentDSLEnabled true, an Agent Script agent, and only classic agents can be released as a new version", bot)
	}
	versions, err := filepath.Glob(filepath.Join(botDir, "*"+botVerSuffix))
	if err != nil {
		return set, err
	}
	if len(versions) != 1 {
		return set, fmt.Errorf("salesforce: agent %s has %d BotVersion files in %s. Keep exactly one: glassops writes the next version at plan time", bot, len(versions), filepath.Base(botDir))
	}
	set.versionFile = versions[0]
	set.version = strings.TrimSuffix(filepath.Base(versions[0]), botVerSuffix)
	verXML, err := os.ReadFile(versions[0])
	if err != nil {
		return set, fmt.Errorf("salesforce: read agent %s version: %w", bot, err)
	}

	seen := map[string]bool{}
	addOnce := func(list *[]string, typ, name string) {
		if !seen[typ+":"+name] {
			seen[typ+":"+name] = true
			*list = append(*list, name)
		}
	}
	for _, pl := range elementValues(verXML, "genAiPlannerName") {
		folder, ok := src.planners[pl]
		if !ok {
			return set, fmt.Errorf("salesforce: agent %s version %s names planner %s, which is not in the package directories", bot, set.version, pl)
		}
		addOnce(&set.planners, typePlanner, pl)
		data, err := os.ReadFile(filepath.Join(folder, pl+plannerSuffix))
		if err != nil {
			return set, fmt.Errorf("salesforce: read planner %s: %w", pl, err)
		}
		for _, t := range elementValues(data, "genAiPluginName") {
			if _, ok := src.topics[t]; ok {
				addOnce(&set.topics, typeTopic, t)
			}
		}
		for _, f := range elementValues(data, "genAiFunctionName") {
			if _, ok := src.functions[f]; ok {
				addOnce(&set.functions, typeFunction, f)
			}
		}
	}
	if len(set.planners) == 0 {
		return set, fmt.Errorf("salesforce: agent %s version %s names no planner (conversationDefinitionPlanners)", bot, set.version)
	}
	for _, t := range set.topics {
		data, err := os.ReadFile(src.topics[t])
		if err != nil {
			return set, fmt.Errorf("salesforce: read topic %s: %w", t, err)
		}
		for _, f := range elementValues(data, "functionName") {
			if _, ok := src.functions[f]; ok {
				addOnce(&set.functions, typeFunction, f)
			}
		}
	}
	for name, path := range src.tests {
		data, err := os.ReadFile(path)
		if err != nil {
			return set, fmt.Errorf("salesforce: read agent test %s: %w", name, err)
		}
		subject, _ := elementValue(data, "subjectName")
		kind, hasKind := elementValue(data, "subjectType")
		if subject == bot && (!hasKind || kind == "AGENT") {
			set.tests = append(set.tests, name)
		}
	}
	sort.Strings(set.tests)
	return set, nil
}

// AgentChanges reports which of bots the change set touches, the agent members in the
// manifest that belong to none of them, and the agent members its destructive manifests
// delete. Every configured bot's set must be readable, changed or not, so a broken one stops
// plan before it matters.
func (p *Provider) AgentChanges(dir string, cs providers.ChangeSet, bots []string) (providers.AgentChangeReport, error) {
	var rep providers.AgentChangeReport
	pkg, err := readManifest(filepath.Join(dir, filepath.FromSlash(cs.Manifest)))
	if err != nil {
		return rep, err
	}
	src, err := indexAgentSource(dir)
	if err != nil {
		return rep, err
	}
	sets := map[string]agentSet{}
	memberSets := map[string]map[string]bool{}
	for _, b := range bots {
		set, err := findAgentSet(src, b)
		if err != nil {
			return rep, err
		}
		sets[b], memberSets[b] = set, set.members()
	}
	changed := map[string]bool{}
	for _, t := range pkg.Types {
		for _, m := range t.Members {
			owned := false
			for _, b := range bots {
				if sets[b].owns(t.Name, m, memberSets[b]) {
					changed[b], owned = true, true
				}
			}
			if !owned && agentTypes[t.Name] {
				rep.Unclaimed = append(rep.Unclaimed, t.Name+":"+m)
			}
		}
	}
	for _, d := range cs.Destructive {
		dm, err := readManifest(filepath.Join(dir, filepath.FromSlash(d)))
		if err != nil {
			return rep, err
		}
		for _, t := range dm.Types {
			if agentTypes[t.Name] {
				for _, m := range t.Members {
					rep.Deleted = append(rep.Deleted, t.Name+":"+m)
				}
			}
		}
	}
	for b := range changed {
		rep.Changed = append(rep.Changed, b)
	}
	sort.Strings(rep.Changed)
	sort.Strings(rep.Unclaimed)
	sort.Strings(rep.Deleted)
	return rep, nil
}

// versionSuffix is a trailing _v<digits>, which the next version's names replace.
var versionSuffix = regexp.MustCompile(`_[vV][0-9]+$`)

// versionedName is name for version n: name without a trailing _v<digits>, then _v<n>.
func versionedName(name string, n int) (string, error) {
	out := versionSuffix.ReplaceAllString(name, "") + "_v" + strconv.Itoa(n)
	if len(out) > maxAPINameLen {
		return "", fmt.Errorf("salesforce: %s for version %d would be %s, longer than %d characters", name, n, out, maxAPINameLen)
	}
	return out, nil
}

// PlanAgents writes each release's new version under <plan dir>/agents/<bot>, takes the
// agents' members out of the manifest and the agent members out of the destructive manifests,
// writes agents/agents.json and agents/package.xml, and updates cs. With no releases it only
// takes the agent members out of the destructive manifests.
func (p *Provider) PlanAgents(dir string, cs *providers.ChangeSet, releases []providers.AgentRelease) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	planDir := filepath.Join(dir, filepath.FromSlash(cs.Dir))
	if _, err := safePlanDir(dir, planDir); err != nil {
		return err
	}
	src, err := indexAgentSource(dir)
	if err != nil {
		return err
	}
	mainPath := filepath.Join(dir, filepath.FromSlash(cs.Manifest))
	pkg, err := readManifest(mainPath)
	if err != nil {
		return err
	}
	root := filepath.Join(planDir, planAgentsDir)
	if err := os.RemoveAll(root); err != nil {
		return err
	}
	copied := manifest{Version: pkg.Version}
	owners := map[string]agentSet{}
	ownerMembers := map[string]map[string]bool{}
	out := make([]providers.AgentRelease, 0, len(releases))
	for _, rel := range releases {
		if rel.ToVersion < 1 || rel.ToVersion <= rel.FromVersion {
			return fmt.Errorf("salesforce: agent %s: version %d does not follow version %d", rel.Bot, rel.ToVersion, rel.FromVersion)
		}
		set, err := findAgentSet(src, rel.Bot)
		if err != nil {
			return err
		}
		owners[rel.Bot], ownerMembers[rel.Bot] = set, set.members()
		dest := filepath.Join(root, rel.Bot)
		members, err := writeAgentVersion(src, set, rel.ToVersion, dest)
		if err != nil {
			return err
		}
		copied.add(members)
		rel.Dir = relSlash(dir, dest)
		rel.Tests = append([]string(nil), set.tests...)
		out = append(out, rel)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bot < out[j].Bot })

	// The main manifest keeps everything but the agents' own members.
	pkg = pkg.without(func(typ, name string) bool {
		for b, set := range owners {
			if set.owns(typ, name, ownerMembers[b]) {
				return true
			}
		}
		return false
	})
	if err := writeManifest(mainPath, pkg); err != nil {
		return err
	}
	// An agent component deleted from the source may still be in use by an older version of
	// the agent, which stays in the org, so plan never deletes one while it releases agents.
	var kept []string
	notDeleted := []string{}
	for _, d := range cs.Destructive {
		path := filepath.Join(dir, filepath.FromSlash(d))
		dm, err := readManifest(path)
		if err != nil {
			return err
		}
		dm = dm.without(func(typ, name string) bool {
			if agentTypes[typ] {
				notDeleted = append(notDeleted, typ+":"+name)
				return true
			}
			return false
		})
		if dm.memberCount() == 0 {
			if err := os.Remove(path); err != nil {
				return err
			}
			continue
		}
		if err := writeManifest(path, dm); err != nil {
			return err
		}
		kept = append(kept, d)
	}
	cs.Destructive = append([]string{}, kept...)

	if len(out) > 0 {
		if err := writeManifest(filepath.Join(planDir, filepath.FromSlash(planAgentsManifest)), copied); err != nil {
			return err
		}
		list, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(planDir, filepath.FromSlash(planAgentsList)), append(list, '\n'), 0o644); err != nil {
			return err
		}
	}

	var dest manifest
	for _, d := range cs.Destructive {
		dm, err := readManifest(filepath.Join(dir, filepath.FromSlash(d)))
		if err != nil {
			return err
		}
		dest.add(dm.Types)
	}
	if len(out) > 0 {
		cs.Agents = out
	}
	cs.Empty = len(out) == 0 && pkg.memberCount() == 0 && dest.memberCount() == 0
	if cs.SHA256, err = planDigest(dir, planDir); err != nil {
		return err
	}
	facts := planFacts(pkg, dest)
	for k, v := range facts {
		cs.Facts[k] = v
	}
	bots := make([]string, 0, len(out))
	versions := map[string]int{}
	for _, r := range out {
		bots = append(bots, r.Bot)
		versions[r.Bot] = r.ToVersion
	}
	cs.Facts["salesforce.agents.changed"] = bots
	cs.Facts["salesforce.agents.next_version"] = versions
	sort.Strings(notDeleted)
	cs.Facts[providers.FactAgentsNotDeleted] = notDeleted
	return nil
}

// writeAgentVersion writes set as version n under dest, in source format, and returns the
// members of the copy, BotVersion aside.
func writeAgentVersion(src *agentSource, set agentSet, n int, dest string) ([]manifestType, error) {
	planners, topics, functions := map[string]string{}, map[string]string{}, map[string]string{}
	// Two source names that make one new name would hide one copy behind the other, and a
	// topic and an action of one name would make the test rewrite ambiguous.
	taken := map[string]string{}
	for _, group := range []struct {
		typ   string
		names []string
		into  map[string]string
	}{{typePlanner, set.planners, planners}, {typeTopic, set.topics, topics}, {typeFunction, set.functions, functions}} {
		for _, old := range group.names {
			nn, err := versionedName(old, n)
			if err != nil {
				return nil, err
			}
			key := nn
			if group.typ == typePlanner {
				key = typePlanner + ":" + nn
			}
			if other, dup := taken[key]; dup {
				return nil, fmt.Errorf("salesforce: agent %s: %s and %s would both be named %s in version %d. Rename one", set.bot, other, group.typ+" "+old, nn, n)
			}
			taken[key] = group.typ + " " + old
			group.into[old] = nn
		}
	}
	version := "v" + strconv.Itoa(n)
	botDest := filepath.Join(dest, "bots", set.bot)

	botXML, err := os.ReadFile(filepath.Join(set.botDir, set.bot+botSuffix))
	if err != nil {
		return nil, err
	}
	if botXML, err = setBotUser(botXML, agentUserPlaceholder); err != nil {
		return nil, fmt.Errorf("salesforce: agent %s: %w", set.bot, err)
	}
	if err := writeFile(filepath.Join(botDest, set.bot+botSuffix), botXML); err != nil {
		return nil, err
	}

	verXML, err := os.ReadFile(set.versionFile)
	if err != nil {
		return nil, err
	}
	verXML = replaceElement(verXML, "fullName", map[string]string{set.version: version})
	// The new version must arrive inactive, so the serving version keeps serving until deploy
	// has tested it. A retrieved file can carry the status it had in its org.
	if verXML, err = setTopLevelText(verXML, "status", "Inactive"); err != nil {
		return nil, fmt.Errorf("salesforce: agent %s version: %w", set.bot, err)
	}
	verXML = replaceElement(verXML, "genAiPlannerName", planners)
	if err := writeFile(filepath.Join(botDest, version+botVerSuffix), verXML); err != nil {
		return nil, err
	}

	for _, old := range set.planners {
		nn := planners[old]
		err := copyAgentTree(src.planners[old], filepath.Join(dest, "genAiPlannerBundles", nn), func(name string, data []byte) (string, []byte) {
			if name == old+plannerSuffix {
				data = replaceElement(data, "genAiPluginName", topics)
				data = replaceElement(data, "genAiFunctionName", functions)
				return nn + plannerSuffix, data
			}
			return name, data
		})
		if err != nil {
			return nil, err
		}
	}
	for _, old := range set.topics {
		data, err := os.ReadFile(src.topics[old])
		if err != nil {
			return nil, err
		}
		self := map[string]string{old: topics[old]}
		data = replaceElement(data, "developerName", self)
		data = replaceElement(data, "localDeveloperName", self)
		data = replaceElement(data, "functionName", functions)
		if err := writeFile(filepath.Join(dest, "genAiPlugins", topics[old]+topicSuffix), data); err != nil {
			return nil, err
		}
	}
	for _, old := range set.functions {
		nn := functions[old]
		err := copyAgentTree(src.functions[old], filepath.Join(dest, "genAiFunctions", nn), func(name string, data []byte) (string, []byte) {
			if name == old+functionSuffix {
				return nn + functionSuffix, data
			}
			return name, data
		})
		if err != nil {
			return nil, err
		}
	}
	names := map[string]string{}
	for k, v := range topics {
		names[k] = v
	}
	for k, v := range functions {
		names[k] = v
	}
	for _, t := range set.tests {
		data, err := os.ReadFile(src.tests[t])
		if err != nil {
			return nil, err
		}
		data, err = rewriteAgentTest(data, names, version)
		if err != nil {
			return nil, fmt.Errorf("salesforce: agent test %s: %w", t, err)
		}
		if err := writeFile(filepath.Join(dest, "aiEvaluationDefinitions", t+agentTestSuffix), data); err != nil {
			return nil, err
		}
	}

	types := []manifestType{{Name: typeBot, Members: []string{set.bot}}}
	add := func(typ string, m map[string]string) {
		if len(m) == 0 {
			return
		}
		t := manifestType{Name: typ}
		for _, v := range m {
			t.Members = append(t.Members, v)
		}
		types = append(types, t)
	}
	add(typePlanner, planners)
	add(typeTopic, topics)
	add(typeFunction, functions)
	if len(set.tests) > 0 {
		types = append(types, manifestType{Name: typeAgentTest, Members: append([]string(nil), set.tests...)})
	}
	return types, nil
}

// nameExpectations are the agent test expectations that compare exact topic or action API
// names. Other expectations, such as bot_response_rating, hold free text and are left alone.
var nameExpectations = map[string]bool{"topic_sequence_match": true, "action_sequence_match": true}

var (
	expectationBlock = regexp.MustCompile(`(?s)<expectation>.*?</expectation>`)
	expectedValue    = regexp.MustCompile(`(?s)<expectedValue>(.*?)</expectedValue>`)
	nameToken        = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_]*`)
)

// rewriteAgentTest points a test at version: topic and action names in its name expectations
// become the new version's names, and subjectVersion is set.
func rewriteAgentTest(data []byte, names map[string]string, version string) ([]byte, error) {
	data = expectationBlock.ReplaceAllFunc(data, func(block []byte) []byte {
		if kind, _ := elementValue(block, "name"); !nameExpectations[kind] {
			return block
		}
		return expectedValue.ReplaceAllFunc(block, func(m []byte) []byte {
			inner := expectedValue.FindSubmatch(m)[1]
			inner = nameToken.ReplaceAllFunc(inner, func(t []byte) []byte {
				if nn, ok := names[string(t)]; ok {
					return []byte(nn)
				}
				return t
			})
			return append(append([]byte("<expectedValue>"), inner...), []byte("</expectedValue>")...)
		})
	})
	if _, ok := elementValue(data, "subjectVersion"); ok {
		return setElement(data, "subjectVersion", version), nil
	}
	for _, after := range []string{"</subjectType>", "</subjectName>"} {
		if i := bytes.Index(data, []byte(after)); i >= 0 {
			end := i + len(after)
			indent := lineIndent(data, i)
			ins := "\n" + indent + "<subjectVersion>" + version + "</subjectVersion>"
			return append(append(append([]byte{}, data[:end]...), ins...), data[end:]...), nil
		}
	}
	return nil, errors.New("it has no subjectName to put subjectVersion after")
}

// setBotUser sets the Bot's botUser, or adds it where the Metadata API expects it: after
// botSource or botMlDomain, before contextVariables and what follows.
func setBotUser(data []byte, user string) ([]byte, error) {
	esc := xmlEscape(user)
	if _, ok := elementValue(data, "botUser"); ok {
		return setElement(data, "botUser", esc), nil
	}
	for _, before := range []string{"<contextVariables>", "<conversationChannelProviders>", "<deploymentStatus>", "<description>", "<label>"} {
		if i := bytes.Index(data, []byte(before)); i >= 0 {
			indent := lineIndent(data, i)
			ins := "<botUser>" + esc + "</botUser>\n" + indent
			return append(append(append([]byte{}, data[:i]...), ins...), data[i:]...), nil
		}
	}
	return nil, errors.New("the Bot file has no element to put botUser before")
}

// fillBotUser replaces the placeholder in a plan copy's Bot file with the real username.
func fillBotUser(data []byte, user string) ([]byte, error) {
	ph := []byte("<botUser>" + agentUserPlaceholder + "</botUser>")
	if bytes.Count(data, ph) != 1 {
		return nil, errors.New("the plan's copy of the Bot does not hold the agent user placeholder once")
	}
	return bytes.Replace(data, ph, []byte("<botUser>"+xmlEscape(user)+"</botUser>"), 1), nil
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// lineIndent is the run of spaces and tabs before position i on its line.
func lineIndent(data []byte, i int) string {
	start := bytes.LastIndexByte(data[:i], '\n') + 1
	j := start
	for j < i && (data[j] == ' ' || data[j] == '\t') {
		j++
	}
	return string(data[start:j])
}

func elementPattern(tag string) *regexp.Regexp {
	q := regexp.QuoteMeta(tag)
	return regexp.MustCompile(`<` + q + `>\s*([^<]*?)\s*</` + q + `>`)
}

// elementValue is the text of the first <tag> element, trimmed.
func elementValue(data []byte, tag string) (string, bool) {
	m := elementPattern(tag).FindSubmatch(data)
	if m == nil {
		return "", false
	}
	return string(m[1]), true
}

// elementValues is the text of every <tag> element, trimmed, in order.
func elementValues(data []byte, tag string) []string {
	var out []string
	for _, m := range elementPattern(tag).FindAllSubmatch(data, -1) {
		out = append(out, string(m[1]))
	}
	return out
}

// replaceElement changes the text of each <tag> element whose text is a key of m to its value.
func replaceElement(data []byte, tag string, m map[string]string) []byte {
	if len(m) == 0 {
		return data
	}
	re := elementPattern(tag)
	return re.ReplaceAllFunc(data, func(match []byte) []byte {
		v := string(re.FindSubmatch(match)[1])
		if nn, ok := m[v]; ok {
			return []byte("<" + tag + ">" + nn + "</" + tag + ">")
		}
		return match
	})
}

// setElement sets the text of the first <tag> element.
func setElement(data []byte, tag, value string) []byte {
	re := elementPattern(tag)
	loc := re.FindIndex(data)
	if loc == nil {
		return data
	}
	repl := []byte("<" + tag + ">" + value + "</" + tag + ">")
	return append(append(append([]byte{}, data[:loc[0]]...), repl...), data[loc[1]:]...)
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// copyAgentTree copies every regular file under from to to, through edit, which can rename a file
// in its folder and change its content. Symlinks are refused.
func copyAgentTree(from, to string, edit func(name string, data []byte) (string, []byte)) error {
	return filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("salesforce: %s is a symlink, which an agent copy does not follow", path)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, data := filepath.Base(rel), data
		if edit != nil {
			name, data = edit(name, data)
		}
		return writeFile(filepath.Join(to, filepath.Dir(rel), name), data)
	})
}

// add merges types into m, member by member, without repeats.
func (m *manifest) add(types []manifestType) {
	for _, t := range types {
		i := -1
		for j := range m.Types {
			if m.Types[j].Name == t.Name {
				i = j
			}
		}
		if i < 0 {
			m.Types = append(m.Types, manifestType{Name: t.Name})
			i = len(m.Types) - 1
		}
		for _, mem := range t.Members {
			if !contains(m.Types[i].Members, mem) {
				m.Types[i].Members = append(m.Types[i].Members, mem)
			}
		}
	}
}

// without is m less the members drop says to drop. A type left with no members is removed.
func (m manifest) without(drop func(typ, name string) bool) manifest {
	out := manifest{Version: m.Version}
	for _, t := range m.Types {
		keep := manifestType{Name: t.Name}
		for _, mem := range t.Members {
			if !drop(t.Name, mem) {
				keep.Members = append(keep.Members, mem)
			}
		}
		if len(keep.Members) > 0 {
			out.Types = append(out.Types, keep)
		}
	}
	return out
}

// writeManifest writes m as a package.xml, types and members sorted.
func writeManifest(path string, m manifest) error {
	types := append([]manifestType(nil), m.Types...)
	sort.Slice(types, func(i, j int) bool { return types[i].Name < types[j].Name })
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<Package xmlns=\"http://soap.sforce.com/2006/04/metadata\">\n")
	for _, t := range types {
		members := append([]string(nil), t.Members...)
		sort.Strings(members)
		b.WriteString("    <types>\n")
		for _, mem := range members {
			b.WriteString("        <members>" + xmlEscape(mem) + "</members>\n")
		}
		b.WriteString("        <name>" + xmlEscape(t.Name) + "</name>\n    </types>\n")
	}
	if m.Version != "" {
		b.WriteString("    <version>" + xmlEscape(m.Version) + "</version>\n")
	}
	b.WriteString("</Package>\n")
	return writeFile(path, []byte(b.String()))
}

// setTopLevelText sets the text of each element named tag directly under the root, and
// leaves elements of that name deeper down alone. A file with no such element is unchanged.
func setTopLevelText(data []byte, tag, value string) ([]byte, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	type span struct{ start, end int64 }
	var spans []span
	depth := 0
	var open int64 = -1
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth == 2 && t.Name.Local == tag {
				open = dec.InputOffset()
			}
		case xml.EndElement:
			if depth == 2 && t.Name.Local == tag && open >= 0 {
				end := dec.InputOffset() - int64(len("</"+tag+">"))
				spans = append(spans, span{open, end})
				open = -1
			}
			depth--
		}
	}
	out := append([]byte{}, data...)
	for i := len(spans) - 1; i >= 0; i-- {
		sp := spans[i]
		if sp.end < sp.start || !bytes.Equal(out[sp.end:sp.end+int64(len("</"+tag+">"))], []byte("</"+tag+">")) {
			return nil, fmt.Errorf("could not set %s", tag)
		}
		out = append(append(append([]byte{}, out[:sp.start]...), value...), out[sp.end:]...)
	}
	return out, nil
}
