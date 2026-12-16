package install

import (
	"bufio"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/plugins/testplugin"
)

// fakeSetupFlag turns the test binary into a plugin's setup command: it
// writes down what it was given, reads one line from standard input, and
// exits with the code it was told to.
const fakeSetupFlag = "--fake-setup"

func TestMain(m *testing.M) {
	testplugin.RunIfChild()
	if len(os.Args) > 3 && os.Args[1] == fakeSetupFlag {
		fakeSetup(os.Args[2], os.Args[3])
		return
	}
	os.Exit(m.Run())
}

func fakeSetup(outFile, code string) {
	var lines []string
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "FOOTMAN_") || strings.HasPrefix(e, "PATH=") || strings.HasPrefix(e, "HOME=") {
			lines = append(lines, e)
		}
	}
	sort.Strings(lines)
	wd, _ := os.Getwd()
	lines = append(lines, "PWD="+wd)
	fmt.Println("hello from the setup step")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	lines = append(lines, "STDIN="+strings.TrimSpace(line))
	if path := os.Getenv(SetupSecretsEnv); path != "" {
		// A plugin that keeps a sign-in leaves it for the install flow;
		// "token" is asked of the owner, so it must not be taken.
		if err := os.WriteFile(path, []byte(`{"refresh_token":"0.rt-from-setup","token":"not-yours"}`), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	if err := os.WriteFile(outFile, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if marker, ok := strings.CutPrefix(code, "unless:"); ok {
		// Succeeds only once the file exists, like a phone that has been
		// linked.
		if _, err := os.Stat(marker); err != nil {
			os.Exit(3)
		}
		os.Exit(0)
	}
	n, _ := strconv.Atoi(code)
	os.Exit(n)
}
