package sitetype

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNextJSIsBoundToLoopback(t *testing.T) {
	for script, next := range map[string]bool{
		"next dev": true, "next dev --turbopack": true, "prisma generate && next dev": true,
		"vite": false, "nuxt dev": false, "nextra dev": false, "astro dev": false,
	} {
		if nextDev.MatchString(script) != next {
			t.Errorf("%q: next dev %v", script, !next)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts": {"dev": "`+script+`"}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		command := nodeType{}.Command(Run{Name: "web", Dir: dir, Port: 22001})
		if strings.HasSuffix(command.Shell, "--port 22001 --hostname 127.0.0.1") != next || !command.PortEnv || command.Shown() != command.Shell {
			t.Errorf("%q: %+v", script, command)
		}
	}
}
