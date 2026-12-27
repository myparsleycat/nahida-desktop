package frameanalysis

import "reflect"

type BindingChange struct {
	Before *Binding `json:"before,omitempty"`
	After  *Binding `json:"after,omitempty"`
}

func (d Draw) BindingChanges(after Draw) (changes []BindingChange, incomplete bool) {
	bySlot := make(map[string]*Binding, len(after.Bindings))
	for i := range after.Bindings {
		b := &after.Bindings[i]
		bySlot[b.Slot] = b
	}
	for i := range d.Bindings {
		a := &d.Bindings[i]
		b := bySlot[a.Slot]
		if b != nil {
			delete(bySlot, a.Slot)
			left, right := *a, *b
			left.Draw, right.Draw = "", ""
			left.Files, right.Files = nil, nil
			if (left.Native == nil) != (right.Native == nil) {
				incomplete = true
				// DX11 logs describe the same CB window in 16-byte registers.
				view, logged := left.Native, right.Constants
				if view == nil {
					view, logged = right.Native, left.Constants
				}
				left.Native, right.Native = nil, nil
				if view.Kind == "cb" && logged != nil && int64(logged.First)*16 == view.SourceOffset &&
					int64(logged.Count)*16 == view.Bytes {
					left.Constants, right.Constants = nil, nil
				}
			}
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
	return changes, incomplete
}
