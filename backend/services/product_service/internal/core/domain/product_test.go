package domain

import "testing"

func opts(ids ...uint) []VariantAttribute {
	out := make([]VariantAttribute, len(ids))
	for i, id := range ids {
		out[i] = VariantAttribute{ID: id}
	}
	return out
}

func TestActiveVariantWithOptions(t *testing.T) {
	const red, blue, m = 1, 2, 3
	p := Product{Variants: []ProductVariant{
		{ID: 10, IsActive: true, Attributes: opts(red, m)},
		{ID: 11, IsActive: false, Attributes: opts(blue, m)},
	}}

	cases := map[string]struct {
		options []VariantAttribute
		wantID  uint // 0 = ไม่ซ้ำ
	}{
		"same options":             {opts(red, m), 10},
		"same options, reordered":  {opts(m, red), 10},
		"only part of the options": {opts(m), 0},
		"extra option":             {opts(red, m, blue), 0},
		"same as a hidden variant": {opts(blue, m), 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var gotID uint
			if v := p.ActiveVariantWithOptions(c.options); v != nil {
				gotID = v.ID
			}
			if gotID != c.wantID {
				t.Errorf("got variant %d, want %d", gotID, c.wantID)
			}
		})
	}
}

func TestNewProduct_RejectsVariantsWithSameOptions(t *testing.T) {
	variant := func(ids ...uint) ProductVariant { return ProductVariant{IsActive: true, Attributes: opts(ids...)} }

	if _, err := NewProduct("Shirt", "", nil, []ProductVariant{variant(1, 3), variant(3, 1)}, nil); err == nil {
		t.Error("two variants with the same options were accepted")
	}
	if _, err := NewProduct("Shirt", "", nil, []ProductVariant{variant(1, 3), variant(2, 3)}, nil); err != nil {
		t.Errorf("different options were rejected: %v", err)
	}
}
