package slash

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// CheckpointItem represents a discoverable git checkpoint for rewind UIs.
type CheckpointItem struct {
	ID        string
	Turn      int
	CommitSHA string
	ShortSHA  string
	Message   string
	When      string
	DiffStat  string
}

// LoadCheckpoints lists up to 15 session checkpoints from git refs and the
// active session's latest in-memory checkpoint.
func LoadCheckpoints(sess Session) []CheckpointItem {
	var items []CheckpointItem
	seenSHA := make(map[string]bool)

	var cwd string
	if sess != nil {
		cwd = sess.Snapshot().Cwd
	}

	if cwd != "" {
		cmd := exec.Command("git", "for-each-ref", "--sort=-creatordate",
			"--format=%(refname:short)|%(objectname:short)|%(objectname)|%(creatordate:relative)|%(subject)",
			"refs/microgravity/checkpoints/")
		cmd.Dir = cwd
		if out, err := cmd.Output(); err == nil {
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				parts := strings.SplitN(line, "|", 5)
				if len(parts) < 3 {
					continue
				}
				refShort, shortSHA, fullSHA := parts[0], parts[1], parts[2]
				when := ""
				subject := ""
				if len(parts) > 3 {
					when = parts[3]
				}
				if len(parts) > 4 {
					subject = parts[4]
				}
				turn := 0
				refParts := strings.Split(refShort, "/")
				if len(refParts) > 0 {
					if tNum, err := strconv.Atoi(refParts[len(refParts)-1]); err == nil {
						turn = tNum
					}
				}
				diffStat := gitDiffShortStat(cwd, fullSHA)
				items = append(items, CheckpointItem{
					ID:        fmt.Sprintf("cp-%d", turn),
					Turn:      turn,
					CommitSHA: fullSHA,
					ShortSHA:  shortSHA,
					Message:   subject,
					When:      when,
					DiffStat:  diffStat,
				})
				seenSHA[fullSHA] = true
				if len(items) >= 15 {
					break
				}
			}
		}
	}

	if sess != nil {
		if latest, ok := sess.LatestCheckpoint(); ok && !seenSHA[latest.CommitSHA] {
			shortSHA := latest.CommitSHA
			if len(shortSHA) > 8 {
				shortSHA = shortSHA[:8]
			}
			diffStat := ""
			if cwd != "" {
				diffStat = gitDiffShortStat(cwd, latest.CommitSHA)
			}
			items = append([]CheckpointItem{{
				ID:        latest.ID,
				Turn:      latest.Turn,
				CommitSHA: latest.CommitSHA,
				ShortSHA:  shortSHA,
				Message:   latest.Message,
				When:      latest.Timestamp.Format("15:04:05"),
				DiffStat:  diffStat,
			}}, items...)
		}
	}

	return items
}

// RestoreCheckpoint restores a selected CheckpointItem on sess.
func RestoreCheckpoint(sess Session, selected CheckpointItem) error {
	if sess == nil {
		return fmt.Errorf("checkpoint manager not initialized")
	}
	if latest, ok := sess.LatestCheckpoint(); ok && (latest.CommitSHA == selected.CommitSHA || latest.ID == selected.ID) {
		_, err := sess.Rewind()
		return err
	}
	return sess.RestoreCheckpoint(selected.CommitSHA)
}

func gitDiffShortStat(repoDir, commitSHA string) string {
	if repoDir == "" || commitSHA == "" {
		return ""
	}
	cmd := exec.Command("git", "diff", "--shortstat", commitSHA)
	cmd.Dir = repoDir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
