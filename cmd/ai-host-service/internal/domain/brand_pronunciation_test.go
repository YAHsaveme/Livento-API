package domain

import (
	"errors"
	"testing"
)

func strPtr(v string) *string { return &v }

func TestCheckBrandPronunciation(t *testing.T) {
	cases := []struct {
		brand, pron string
		ok          bool
	}{
		{"Livento", "Lai-ven-to", true},
		{"Livento", "", true},
		{"", "", true},
		{"Lai", "Laila", true}, // only a whole word counts
		{"", "Lai-ven-to", false},
		{"   ", "Lai-ven-to", false},
		{"Livento", "livento", false},
		{"Livento", "Lai Livento", false},
		{"Đông Á", "Dong A", false},
		{"Ven", "Lai-ven-to", false},
	}
	for _, c := range cases {
		err := CheckBrandPronunciation(c.brand, c.pron)
		if c.ok && err != nil {
			t.Errorf("%q/%q: unexpected %v", c.brand, c.pron, err)
		}
		if !c.ok && !errors.Is(err, ErrProductInvalid) {
			t.Errorf("%q/%q: got %v, want ErrProductInvalid", c.brand, c.pron, err)
		}
	}
}

// The repository calls ResolveBrandPronunciation with the pair read under the row lock. These cases are the
// interleavings the lock serialises: each update is checked against what the other one already committed.
func TestResolveBrandPronunciationAgainstTheLockedRow(t *testing.T) {
	// A set the pronunciation and committed; B then changes the brand to a word the pronunciation contains.
	in := ProductInput{Brand: strPtr("Lai")}
	if err := ResolveBrandPronunciation("Livento", "Lai-ven-to", &in); !errors.Is(err, ErrProductInvalid) {
		t.Fatalf("B must see A's pronunciation and be refused: %v", err)
	}
	// B changed the brand to "Lai" and committed; A then sets a pronunciation containing it.
	in = ProductInput{BrandPronunciation: strPtr("Lai-ven-to")}
	if err := ResolveBrandPronunciation("Lai", "", &in); !errors.Is(err, ErrProductInvalid) {
		t.Fatalf("A must see B's brand and be refused: %v", err)
	}
	// A pronunciation-only update uses the stored brand.
	in = ProductInput{BrandPronunciation: strPtr("Lai-ven-to")}
	if err := ResolveBrandPronunciation("Livento", "", &in); err != nil {
		t.Fatal(err)
	}
	if err := ResolveBrandPronunciation("", "", &in); !errors.Is(err, ErrProductInvalid) {
		t.Fatalf("a pronunciation without a stored brand must be refused: %v", err)
	}
	// Clearing the brand clears the stored pronunciation instead of refusing.
	in = ProductInput{Brand: strPtr("")}
	if err := ResolveBrandPronunciation("Livento", "Lai-ven-to", &in); err != nil || in.BrandPronunciation == nil || *in.BrandPronunciation != "" {
		t.Fatalf("clearing the brand clears its pronunciation: %v %+v", err, in)
	}
	in = ProductInput{Brand: strPtr(""), BrandPronunciation: strPtr("Lai-ven-to")}
	if err := ResolveBrandPronunciation("Livento", "", &in); !errors.Is(err, ErrProductInvalid) {
		t.Fatalf("clearing the brand while sending a pronunciation must be refused: %v", err)
	}
	// Updates that touch neither field are not checked (legacy rows stay editable).
	in = ProductInput{Name: strPtr("Áo")}
	if err := ResolveBrandPronunciation("", "Lai-ven-to", &in); err != nil || in.BrandPronunciation != nil {
		t.Fatalf("untouched pair: %v %+v", err, in)
	}
}
