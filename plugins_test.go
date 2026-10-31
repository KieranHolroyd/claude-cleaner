package main

import "testing"

func mkFrame(path string, names ...string) *frame {
	f := &frame{path: path, name: path[lastSlash(path)+1:], names: map[string]struct{}{}}
	for _, n := range names {
		f.names[n] = struct{}{}
		f.list = append(f.list, n)
	}
	return f
}

func lastSlash(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' {
			return i
		}
	}
	return -1
}

func TestMatcher(t *testing.T) {
	p := &Plugin{ID: "t", Name: "T", Rules: []*Rule{
		{Path: "node_modules", Markers: []string{"package.json"}},
		{Path: "vendor/bundle", Markers: []string{"Gemfile"}},
		{Path: "bin", Markers: []string{"*.csproj"}},
		{Path: "Library", MarkersAll: []string{"Assets", "ProjectSettings"}},
		{Path: "cmake-build-*", Markers: []string{"CMakeLists.txt"}},
		{Path: "target", Markers: []string{"Cargo.toml"}, NotMarkers: []string{"pom.xml"}},
		{Path: ".venv", Contains: []string{"pyvenv.cfg"}},
	}}
	for _, r := range p.Rules {
		r.plugin = p
		r.parts = splitPath(r.Path)
	}
	m := newMatcher([]*Plugin{p})
	proj := mkFrame("/p", "package.json", "Gemfile", "app.csproj", "Assets", "CMakeLists.txt", "Cargo.toml")
	vendor := mkFrame("/p/vendor", "bundle")
	vendor.parent = proj
	cases := []struct {
		f    *frame
		name string
		want string
	}{
		{proj, "node_modules", "node_modules"},
		{vendor, "bundle", "vendor/bundle"},
		{proj, "bundle", ""},
		{proj, "bin", "bin"},
		{proj, "Library", ""}, // ProjectSettings missing
		{proj, "cmake-build-debug", "cmake-build-*"},
		{proj, "target", "target"},
		{mkFrame("/q", "Cargo.toml", "pom.xml"), "target", ""},
		{mkFrame("/q", "README"), "node_modules", ""},
		{mkFrame("/nonexistent", ".venv"), ".venv", ""}, // no pyvenv.cfg on disk
	}
	for _, c := range cases {
		got := ""
		if r := m.match(c.f, c.name); r != nil {
			got = r.Path
		}
		if got != c.want {
			t.Errorf("%s/%s: got %q want %q", c.f.path, c.name, got, c.want)
		}
	}
}
