package query

import "m31labs.dev/canopy/pkg/model"

// SelectIndex returns matching symbols in index file order and each file's symbol order.
func SelectIndex(idx *model.Index, sel Selector) []model.Symbol {
	if idx == nil {
		return nil
	}
	var matches []model.Symbol
	for _, file := range idx.Files {
		for _, sym := range file.Symbols {
			if sel.Match(sym) {
				matches = append(matches, sym)
			}
		}
	}
	return matches
}

// SelectIndexString parses expr as a selector and applies it to idx.
func SelectIndexString(idx *model.Index, expr string) ([]model.Symbol, error) {
	sel, err := ParseSelector(expr)
	if err != nil {
		return nil, err
	}
	return SelectIndex(idx, sel), nil
}
