package main

import (
	"errors"
	"testing"
)

func pool() []who {
	return []who{
		{Number: "+15550101", Display: "Sam Lee", Names: []string{"Sam Lee", "Samuel"}, Contact: true},
		{Number: "+15550102", Display: "Kate Park", Names: []string{"Kate Park"}, Contact: true},
		{Number: "+15550103", Display: "Kate Wong", Names: []string{"Kate Wong"}, Contact: true},
		{Number: "+15550104", Display: "Mom", Names: []string{"Mom", "Maria Ng"}, Contact: true},
		{Number: "+15550105", Display: "José Núñez", Names: []string{"José Núñez"}, Contact: true},
		{Number: "+15550106", Display: "Stranger Sam", Names: []string{"Stranger Sam"}},
	}
}

func TestResolve(t *testing.T) {
	for _, tc := range []struct {
		spoken string
		exact  bool
		want   string // Display, or "" for an error of the kind in errKind
		kind   string // "ambiguous", "notfound", "suggest"
	}{
		{"Sam Lee", true, "Sam Lee", ""},
		{"sam lee", true, "Sam Lee", ""},
		{"Lee Sam", true, "Sam Lee", ""},       // words in another order
		{"Sam", true, "Sam Lee", ""},           // a whole word; the stranger is not in a send pool
		{"Mom", true, "Mom", ""},               // a nickname
		{"maria", true, "Mom", ""},             // another name of the same person
		{"jose nunez", true, "José Núñez", ""}, // accents folded
		{"Kate", true, "", "ambiguous"},
		{"Kate Park", true, "Kate Park", ""},
		{"Cate Park", true, "", "suggest"},
		{"Cate", false, "", "ambiguous"},
		{"Sa", true, "", "suggest"},
		{"Sa", false, "Sam Lee", ""}, // reading allows a prefix
		{"Zed", true, "", "notfound"},
		{"+15550104", true, "Mom", ""},
		{"1 555 0104", true, "Mom", ""},
		{"+15559999", true, "", "notfound"},
		{"5", false, "", "notfound"},
	} {
		p := pool()
		if tc.exact {
			p = p[:5] // sending: saved contacts only
		}
		got, err := resolve(tc.spoken, p, tc.exact)
		switch tc.kind {
		case "":
			if err != nil || got.Display != tc.want {
				t.Errorf("resolve(%q, exact=%v) = %q, %v; want %q", tc.spoken, tc.exact, got.Display, err, tc.want)
			}
		case "ambiguous":
			var e *ambiguousError
			if !errors.As(err, &e) {
				t.Errorf("resolve(%q) = %q, %v; want ambiguous", tc.spoken, got.Display, err)
			}
		case "notfound":
			var e *notFoundError
			if !errors.As(err, &e) {
				t.Errorf("resolve(%q) = %q, %v; want not found", tc.spoken, got.Display, err)
			}
		case "suggest":
			var e *suggestError
			if !errors.As(err, &e) {
				t.Errorf("resolve(%q) = %q, %v; want suggestion", tc.spoken, got.Display, err)
			}
		}
	}
}

func TestResolvePrefersSavedContactsAtTheSameTier(t *testing.T) {
	got, err := resolve("Sam", pool(), false)
	if err != nil || got.Display != "Sam Lee" {
		t.Errorf("resolve = %q, %v; want the saved Sam Lee", got.Display, err)
	}
	// Two strangers tie.
	two := []who{{Number: "+1", Display: "Alex One", Names: []string{"Alex One"}}, {Number: "+2", Display: "Alex Two", Names: []string{"Alex Two"}}}
	_, err = resolve("Alex", two, false)
	var e *ambiguousError
	if !errors.As(err, &e) || len(e.Options) != 2 {
		t.Fatalf("err = %v", err)
	}
	mustContain(t, err.Error(), "not in your contacts")
}

func TestSameNameIsToldApart(t *testing.T) {
	in := disambiguateDisplays([]who{
		{Number: "+15550111", Display: "Alex"}, {Number: "+15550122", Display: "alex"}, {Number: "+15550133", Display: "Kim"},
	})
	if in[0].Display != "Alex (number ending 11)" || in[1].Display != "alex (number ending 22)" || in[2].Display != "Kim" {
		t.Errorf("displays = %+v", in)
	}
}

func TestTypo(t *testing.T) {
	for _, tc := range []struct {
		spoken, name string
		want         bool
	}{
		{"cate", "kate", true}, {"katy", "katie", true}, {"stephen", "steven", true}, {"jon", "john", true},
		{"noel", "noah", false}, {"sam", "tom", false},
	} {
		if got := typo(tc.spoken, tc.name); got != tc.want {
			t.Errorf("typo(%q, %q) = %v, want %v", tc.spoken, tc.name, got, tc.want)
		}
	}
}

func TestEditDistance(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{{"kate", "cate", 1}, {"kate", "kait", 2}, {"kate", "kate", 0}, {"", "ab", 2}, {"kitten", "sitting", 3}, {"noa", "noah", 1}} {
		if got := editDistance([]rune(tc.a), []rune(tc.b)); got != tc.want {
			t.Errorf("editDistance(%q,%q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
