package salesforce

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/glassops-platform/glassops/internal/providers"
)

// agentMetadataDir builds the metadata-format folder a validate or a full deploy sends when the
// change set releases agents. sf skips hidden folders, so the copies under .glassops/plan are
// invisible to a manifest deploy. The folder holds the main manifest converted from the
// project, each agent copy with its agent user filled in and converted, one package.xml for
// both, and the destructive manifests under the names the Metadata API reads. The caller
// removes the returned root when done.
func (p *Provider) agentMetadataDir(ctx context.Context, sess *session, dir string, cs providers.ChangeSet, users map[string]string) (mdDir, root string, err error) {
	if err := checkAgentUsers(cs, users); err != nil {
		return "", "", err
	}
	planDir := path.Clean(cs.Dir)
	for _, rel := range cs.Agents {
		clean := path.Clean(rel.Dir)
		if filepath.IsAbs(rel.Dir) || !strings.HasPrefix(clean, planDir+"/"+planAgentsDir+"/") {
			return "", "", fmt.Errorf("salesforce: agent %s copy %q is not inside the plan's agents folder", rel.Bot, rel.Dir)
		}
	}
	root, err = os.MkdirTemp(p.tempDir, "glassops-agents-")
	if err != nil {
		return "", "", err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(root)
			root = ""
		}
	}()
	if err := ownForceIgnore(root); err != nil {
		return "", "", err
	}
	mdDir = filepath.Join(root, "md")
	if err := os.MkdirAll(mdDir, 0o755); err != nil {
		return "", "", err
	}

	var merged manifest
	mainPath := filepath.Join(dir, filepath.FromSlash(cs.Manifest))
	pkg, err := readManifest(mainPath)
	if err != nil {
		return "", "", err
	}
	merged.Version = pkg.Version
	if pkg.memberCount() > 0 {
		out := filepath.Join(root, "main")
		if _, err := p.sf(ctx, sess, dir, "project", "convert", "source", "--manifest", mainPath, "--output-dir", out); err != nil {
			return "", "", fmt.Errorf("salesforce: convert the change set to metadata format: %w", err)
		}
		if err := mergeMetadata(out, mdDir, &merged); err != nil {
			return "", "", err
		}
	}
	for _, rel := range cs.Agents {
		src := filepath.Join(root, "src", rel.Bot)
		if err := copyAgentTree(filepath.Join(dir, filepath.FromSlash(rel.Dir)), src, nil); err != nil {
			return "", "", err
		}
		// The tests name the new version, which the target does not have yet, so they are
		// deployed on their own after the deploy. See deployAgentTests.
		if err := os.RemoveAll(filepath.Join(src, agentTestsFolder)); err != nil {
			return "", "", err
		}
		botFile := filepath.Join(src, "bots", rel.Bot, rel.Bot+botSuffix)
		data, err := os.ReadFile(botFile)
		if err != nil {
			return "", "", fmt.Errorf("salesforce: agent %s copy has no Bot file: %w", rel.Bot, err)
		}
		if data, err = fillBotUser(data, users[rel.Bot]); err != nil {
			return "", "", fmt.Errorf("salesforce: agent %s: %w", rel.Bot, err)
		}
		if err := os.WriteFile(botFile, data, 0o644); err != nil {
			return "", "", err
		}
		out := filepath.Join(root, "agent-"+rel.Bot)
		if _, err := p.sf(ctx, sess, dir, "project", "convert", "source", "--source-dir", src, "--output-dir", out); err != nil {
			return "", "", fmt.Errorf("salesforce: convert agent %s to metadata format: %w", rel.Bot, err)
		}
		if err := convertedSomething(out); err != nil {
			return "", "", fmt.Errorf("salesforce: agent %s: %w", rel.Bot, err)
		}
		if err := mergeMetadata(out, mdDir, &merged); err != nil {
			return "", "", err
		}
	}
	if merged.memberCount() == 0 {
		return "", "", errors.New("salesforce: the change set converts to no components")
	}
	if err := writeManifest(filepath.Join(mdDir, "package.xml"), merged); err != nil {
		return "", "", err
	}
	for _, d := range cs.Destructive {
		name := "destructiveChangesPost.xml"
		if path.Base(d) == preDestructiveName {
			name = preDestructiveName
		}
		dest := filepath.Join(mdDir, name)
		if _, err := os.Stat(dest); err == nil {
			return "", "", fmt.Errorf("salesforce: the change set has more than one %s", name)
		}
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(d)))
		if err != nil {
			return "", "", err
		}
		if err := os.WriteFile(dest, data, 0o644); err != nil {
			return "", "", err
		}
	}
	return mdDir, root, nil
}

// agentTestsFolder is the folder of an agent copy that holds its AiEvaluationDefinition files.
const agentTestsFolder = "aiEvaluationDefinitions"

// deployAgentTests deploys the agent tests of rel's copy, with no Apex tests run. A test names
// the new version in subjectVersion, and Salesforce refuses one whose version is not on the
// target ("BotVersion not found"), so the tests can be in neither the validate nor the main
// deploy. They go once the main deploy has put the new version there.
func (p *Provider) deployAgentTests(ctx context.Context, sess *session, dir string, rel providers.AgentRelease) (string, error) {
	if len(rel.Tests) == 0 {
		return "", nil
	}
	clean := path.Clean(rel.Dir)
	if filepath.IsAbs(rel.Dir) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("salesforce: agent %s copy %q is outside the project", rel.Bot, rel.Dir)
	}
	root, err := os.MkdirTemp(p.tempDir, "glassops-agent-tests-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(root)
	if err := ownForceIgnore(root); err != nil {
		return "", err
	}
	src := filepath.Join(root, "src")
	if err := copyAgentTree(filepath.Join(dir, filepath.FromSlash(clean), agentTestsFolder), filepath.Join(src, agentTestsFolder), nil); err != nil {
		return "", fmt.Errorf("salesforce: agent %s tests: %w", rel.Bot, err)
	}
	md := filepath.Join(root, "md")
	if _, err := p.sf(ctx, sess, dir, "project", "convert", "source", "--source-dir", src, "--output-dir", md); err != nil {
		return "", fmt.Errorf("salesforce: convert agent %s tests to metadata format: %w", rel.Bot, err)
	}
	if err := convertedSomething(md); err != nil {
		return "", fmt.Errorf("salesforce: agent %s tests: %w", rel.Bot, err)
	}
	env, runErr := p.sf(ctx, sess, dir, "project", "deploy", "start",
		"--metadata-dir", md,
		"--target-org", sess.alias,
		"--wait", "30",
		"--test-level", "NoTestRun",
	)
	res, err := p.readDeploy(ctx, sess, dir, env, runErr, false, nil)
	if err != nil {
		return "", err
	}
	if res.TimedOut {
		return res.ID, fmt.Errorf("the deploy of its tests (%s) did not finish within 30 minutes", res.ID)
	}
	if !res.Passed {
		if len(res.Problems) == 0 {
			return res.ID, fmt.Errorf("the deploy of its tests (%s) failed", res.ID)
		}
		return res.ID, fmt.Errorf("the deploy of its tests (%s) failed: %s", res.ID, strings.Join(res.Problems, "; "))
	}
	return res.ID, nil
}

// convertedSomething is an error when a convert wrote no components. sf exits 0 with an empty
// package.xml when it ignores everything it was given, and going on would leave the agent out
// of the validate and the deploy with nothing to say so.
func convertedSomething(mdDir string) error {
	pkg, err := readManifest(filepath.Join(mdDir, "package.xml"))
	if err != nil {
		return err
	}
	if pkg.memberCount() == 0 {
		return errors.New("the convert to metadata format returned no components, so nothing of it would be deployed")
	}
	return nil
}

// checkAgentUsers requires a username for every agent in cs whose digest is the plan's.
func checkAgentUsers(cs providers.ChangeSet, users map[string]string) error {
	for _, rel := range cs.Agents {
		u := users[rel.Bot]
		if u == "" {
			return fmt.Errorf("salesforce: agent %s has no agent user. Set targets.<name>.agents.%s.user", rel.Bot, rel.Bot)
		}
		if providers.AgentUserDigest(u) != rel.UserSHA256 {
			return fmt.Errorf("salesforce: agent %s's user is not the one the plan was made with. Plan again", rel.Bot)
		}
	}
	return nil
}

// mergeMetadata moves a converted folder's files into md and its package.xml members into
// merged. A file both hold is an error, because one would hide the other.
func mergeMetadata(from, md string, merged *manifest) error {
	pkg, err := readManifest(filepath.Join(from, "package.xml"))
	if err != nil {
		return err
	}
	if merged.Version == "" {
		merged.Version = pkg.Version
	}
	merged.add(pkg.Types)
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		if rel == "package.xml" {
			return nil
		}
		dest := filepath.Join(md, rel)
		if _, err := os.Stat(dest); err == nil {
			return fmt.Errorf("salesforce: %s is in the change set twice", filepath.ToSlash(rel))
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return writeFile(dest, data)
	})
}

// appendTestLevel adds the test level flags of a validate or deploy.
func appendTestLevel(args []string, level string, tests []string) []string {
	if level == "" {
		return args
	}
	args = append(args, "--test-level", level)
	if level == "RunSpecifiedTests" {
		for _, t := range tests {
			args = append(args, "--tests", t)
		}
	}
	return args
}
