//go:build verifyteardown && linux

package verifyteardown

import (
	"fmt"
	"sort"
	"strings"
)

const (
	vPass          = "pass"
	vFail          = "fail"
	vTimeout       = "fail: timeout"
	vNotExercised  = "not exercised"
	vNotRunAgent   = "not run: agent context"
	vNotRunNoBase  = "not run: no base"
	vNACannotReach = "n/a: cannot reach af"
	vNAShape       = "n/a: shape cannot exist"
	vLimitDetached = "limit: detached"
)

const resultsHeader = "stage\tcell\tkr\tcommand\tenvironment\tstart\tfolder\tbinary\tvcs_revision\tvcs_modified\tstatus\tevidence\tverdict\n"

type row struct {
	Stage, Cell, KR, Command, Environment, Start, Folder, Binary, VCSRevision, VCSModified, Status, Evidence, Verdict string
}

func (r row) fields() []string {
	return []string{r.Stage, r.Cell, r.KR, r.Command, r.Environment, r.Start, r.Folder, r.Binary, r.VCSRevision, r.VCSModified, r.Status, r.Evidence, r.Verdict}
}

// tsv keeps every row on one line of exactly 13 columns, because the ACs read the file with awk -F'\t'
// and a wrapper-logged argument can carry anything.
func (r row) tsv() string {
	f := r.fields()
	for i := range f {
		f[i] = strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(f[i])
	}
	return strings.Join(f, "\t") + "\n"
}

func parseResultsTSV(data string) ([]row, error) {
	var out []row
	for i, line := range strings.Split(strings.TrimSuffix(data, "\n"), "\n") {
		if i == 0 {
			if line+"\n" != resultsHeader {
				return nil, fmt.Errorf("results.tsv header = %q", line)
			}
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 13 {
			return nil, fmt.Errorf("results.tsv line %d has %d columns", i+1, len(f))
		}
		out = append(out, row{f[0], f[1], f[2], f[3], f[4], f[5], f[6], f[7], f[8], f[9], f[10], f[11], f[12]})
	}
	return out, nil
}

func summaryText(rows []row) string {
	counts := map[string]int{}
	for _, r := range rows {
		counts[r.Stage+"\t"+r.KR+"\t"+r.Verdict]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s\t%d\n", k, counts[k])
	}
	fmt.Fprintf(&b, "total\t%d\n", len(rows))
	return b.String()
}
