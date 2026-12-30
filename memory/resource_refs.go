package memory

import "github.com/yurika0211/aestus/memory/resource"

// Preserve source order and require one version per logical resource in a
// note. Version changes belong in a new note or an explicit state transition.
func mergeResourceRefs(old, incoming []resource.Ref) ([]resource.Ref, error) {
	if len(old)+len(incoming) == 0 {
		return nil, nil
	}
	seen := make(map[string]string)
	var refs []resource.Ref
	for _, group := range [][]resource.Ref{old, incoming} {
		for _, ref := range group {
			if !ref.Valid() {
				return nil, resource.ErrInvalid
			}
			if version, ok := seen[ref.ID]; ok {
				if version != ref.Version {
					return nil, resource.ErrConflict
				}
				continue
			}
			seen[ref.ID] = ref.Version
			refs = append(refs, ref)
		}
	}
	return refs, nil
}
