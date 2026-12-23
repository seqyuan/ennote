package skills

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeFilterSkill(t *testing.T, root, id string) {
	t.Helper()
	dir := filepath.Join(root, id)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "skill.json"),
		[]byte(`{"id":"`+id+`","version":"1","prompt":"SKILL.md"}`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# "+id+"\nbody\n"), 0o644))
}

func TestFilterCatalogByIDsKeepsWhitelistedLeavesAndLiveCategories(t *testing.T) {
	root := t.TempDir()
	writeFilterSkill(t, root, "keep")
	writeFilterSkill(t, root, "drop")
	category := filepath.Join(root, "group")
	require.NoError(t, os.MkdirAll(category, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(category, "category.md"), []byte("---\ndescription: Group.\n---\n# group\n"), 0o644))
	writeFilterSkill(t, category, "nested-keep")
	writeFilterSkill(t, category, "nested-drop")
	emptyCategory := filepath.Join(root, "empty-group")
	require.NoError(t, os.MkdirAll(emptyCategory, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(emptyCategory, "category.md"), []byte("---\ndescription: Empty.\n---\n# empty\n"), 0o644))
	writeFilterSkill(t, emptyCategory, "all-dropped")

	catalog := BuildCatalog([]SourceRoot{{Name: "user", Path: root, Priority: 0}})
	require.NotEmpty(t, catalog.Roots)

	// Empty whitelist: unchanged.
	assert.Equal(t, catalog, FilterCatalogByIDs(catalog, nil))

	filtered := FilterCatalogByIDs(catalog, map[string]bool{"keep": true, "nested-keep": true})
	ids := map[string]bool{}
	for _, skill := range filtered.Skills {
		ids[skill.Manifest.ID] = true
	}
	assert.Equal(t, map[string]bool{"keep": true, "nested-keep": true}, ids)

	var walk func(nodes []*CatalogNode)
	names := map[string]bool{}
	walk = func(nodes []*CatalogNode) {
		for _, node := range nodes {
			names[node.Name] = true
			walk(node.Children)
		}
	}
	walk(filtered.Roots)
	assert.True(t, names["group"], "category with a surviving descendant stays")
	assert.False(t, names["empty-group"], "category whose leaves all dropped goes")
	assert.False(t, names["drop"])
	assert.False(t, names["nested-drop"])
	assert.False(t, names["all-dropped"])
}
