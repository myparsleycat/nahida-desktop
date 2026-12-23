package frameanalysis

import "reflect"

type BindingChange struct {
	Before *Binding `json:"before,omitempty"`
	After  *Binding `json:"after,omitempty"`
}

func (d Draw) BindingChanges(after Draw) []BindingChange {
	bySlot := make(map[string]*Binding, len(after.Bindings))
	for i := range after.Bindings {
		b := &after.Bindings[i]
		bySlot[b.Slot] = b
	}
	var changes []BindingChange
	for i := range d.Bindings {
		a := &d.Bindings[i]
		b := bySlot[a.Slot]
		if b != nil {
			delete(bySlot, a.Slot)
			left, right := *a, *b
			left.Draw, right.Draw = "", ""
			left.Files, right.Files = nil, nil
			if reflect.DeepEqual(left, right) {
				continue
			}
		}
		changes = append(changes, BindingChange{Before: a, After: b})
	}
	for i := range after.Bindings {
		b := &after.Bindings[i]
		if bySlot[b.Slot] != nil {
			changes = append(changes, BindingChange{After: b})
		}
	}
	return changes
}
