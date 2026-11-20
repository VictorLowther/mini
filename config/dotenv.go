package config

import (
	"bufio"
	"os"
	"strings"
)

// LoadEnv parses a dotenv file of `KEY='value'` lines (the format python-dotenv's
// set_key writes) and returns it in file order. Missing files yield an empty map.
// LoadEnv parses a KEY=VALUE file. It is the last survivor of mini's global .env:
// the file is retired (cmd/mini/dotenv.go migrates its settings into the session
// database and renames it), and this reader stays for exactly as long as that move
// has to work on somebody's existing install. Its writers are gone with the file's
// purpose -- SetEnvValue, DeleteEnvValue and writeLines went together, which also
// closes survey 6.10's duplicate-key asymmetry by making the question unaskable:
// there is no longer a code path that sets a line, replaces the first match, breaks,
// and leaves LoadEnv to honour the last.
func LoadEnv(path string) (map[string]string, error) {
	values := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return values, nil
		}
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, raw, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = unquote(strings.TrimSpace(raw))
	}
	return values, sc.Err()
}

func unquote(v string) string {
	if len(v) >= 2 {
		if q := v[0]; (q == '\'' || q == '"') && v[len(v)-1] == q {
			inner := v[1 : len(v)-1]
			if q == '\'' {
				return inner
			}
			return strings.NewReplacer(`\n`, "\n", `\t`, "\t", `\"`, `"`, `\\`, `\`).Replace(inner)
		}
	}
	return v
}
