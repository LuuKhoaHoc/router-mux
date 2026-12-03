package jsonx

import "testing"

func TestRoundTripKeepsOrderAndNumbers(t *testing.T) {
	in := `{"z":1,"a":{"y":[1,2.50,{"k":null}],"b":true},"big":12345678901234567890,"s":"é<>&\n"}`
	v, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := Marshal(v)
	want := `{"z":1,"a":{"y":[1,2.50,{"k":null}],"b":true},"big":12345678901234567890,"s":"é<>&\n"}`
	if string(out) != want {
		t.Fatalf("got %s", out)
	}
}

func TestSetDeleteOrder(t *testing.T) {
	o := Obj("a", 1, "b", 2)
	o.Set("a", 3)
	o.Set("c", 4)
	o.Delete("b")
	o.Set("b", 5)
	if got := string(MustMarshal(o)); got != `{"a":3,"c":4,"b":5}` {
		t.Fatal(got)
	}
}

func TestParseErrors(t *testing.T) {
	for _, bad := range []string{``, `{`, `{"a":1} x`, `[1,]`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
	if _, err := ParseObject([]byte(`[1]`)); err == nil {
		t.Error("array is not an object")
	}
}

func TestCloneIsDeep(t *testing.T) {
	o := Obj("a", Obj("b", []any{"x"}))
	c := o.Clone()
	c.Obj("a").Set("b", "changed")
	if string(MustMarshal(o)) != `{"a":{"b":["x"]}}` {
		t.Fatal("original mutated")
	}
}
