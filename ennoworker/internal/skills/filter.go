package skills

// FilterCatalogByIDs keeps only the skill leaves whose manifest ID is in
// allowed; a category survives only with a surviving descendant. The flat
// Skills list is filtered the same way. An empty allowed map returns the
// catalog unchanged: the caller decides when a whitelist applies (a Hero with
// no `available` bindings keeps the full public catalog).
func FilterCatalogByIDs(catalog *Catalog, allowed map[string]bool) *Catalog {
	if catalog == nil || len(allowed) == 0 {
		return catalog
	}
	filtered := &Catalog{Diagnostics: catalog.Diagnostics}
	for _, root := range catalog.Roots {
		if node := filterCatalogNode(root, allowed); node != nil {
			filtered.Roots = append(filtered.Roots, node)
		}
	}
	for _, skill := range catalog.Skills {
		if allowed[skill.Manifest.ID] {
			filtered.Skills = append(filtered.Skills, skill)
		}
	}
	return filtered
}

func filterCatalogNode(node *CatalogNode, allowed map[string]bool) *CatalogNode {
	if node.Kind == NodeSkill {
		if node.Skill != nil && allowed[node.Skill.Manifest.ID] {
			return node
		}
		return nil
	}
	kept := *node
	kept.Children = nil
	for _, child := range node.Children {
		if survivor := filterCatalogNode(child, allowed); survivor != nil {
			kept.Children = append(kept.Children, survivor)
		}
	}
	if len(kept.Children) == 0 {
		return nil
	}
	return &kept
}
