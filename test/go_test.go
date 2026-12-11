package test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"testing"
)

// 用 Go 的文件覆盖机制把白盒测试编入原包，不在源码目录生成文件。
func TestInternal(t *testing.T) {
	files, err := filepath.Glob("_go/*/*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("test/_go 下没有找到 Go 测试")
	}
	replace := make(map[string]string)
	packages := make(map[string]bool)
	for _, file := range files {
		pkg := filepath.Base(filepath.Dir(file))
		packages[pkg] = true
		replace[filepath.Join("../internal", pkg, filepath.Base(file))] = file
	}
	// 外层 go test 的缓存也需要感知子进程读取的源码和样例变化。
	for dir := range packages {
		if _, err := os.ReadDir(filepath.Join("../internal", dir)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.ReadDir("fixtures"); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"test", "-overlay=" + overlay, "-count=1", "-vet=all"}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "-race" && setting.Value == "true" {
				args = append(args, "-race")
			}
		}
	}
	if testing.Verbose() {
		args = append(args, "-v")
	}
	for pkg := range packages {
		t.Run(pkg, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), "go", args...)
			cmd.Args = append(cmd.Args, "../internal/"+pkg)
			output, err := cmd.CombinedOutput()
			t.Logf("\n%s", output)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
