package permit

import (
	"bytes"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func syntheticProvenance() *Provenance {
	return &Provenance{
		AgentAuthored: true, Evidence: "incomplete", Reasons: []string{"shallow_clone"}, Commits: 2, CommitsScanned: 14,
		PullRequests: []int{123}, Identities: []string{"Claude <noreply@anthropic.com>"}, Sources: []string{"commit_trailer"},
	}
}

func TestProvenanceIsSigned(t *testing.T) {
	s := NewHMAC(testKey(1))
	p := syntheticPermit()
	p.Provenance = syntheticProvenance()
	if err := Sign(&p, s); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "permit.json")
	if err := Write(path, p); err != nil {
		t.Fatal(err)
	}
	read, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read.Provenance, p.Provenance) {
		t.Fatalf("read back %+v", read.Provenance)
	}
	if err := Verify(read, s, syntheticExpect()); err != nil {
		t.Fatal(err)
	}
	// Changing any field, or dropping the block, breaks the signature. A field added later is
	// covered too, because the loop goes over the type.
	typ := reflect.TypeOf(Provenance{})
	for i := range typ.NumField() {
		changed := *syntheticProvenance()
		f := reflect.ValueOf(&changed).Elem().Field(i)
		switch f.Kind() {
		case reflect.Bool:
			f.SetBool(!f.Bool())
		case reflect.Int:
			f.SetInt(f.Int() + 1)
		case reflect.String:
			f.SetString(f.String() + "x")
		case reflect.Slice:
			f.Set(f.Slice(0, 0))
		default:
			t.Fatalf("no change for %s", typ.Field(i).Name)
		}
		bad := read
		bad.Provenance = &changed
		if err := Verify(bad, s, syntheticExpect()); !errors.Is(err, ErrSignature) {
			t.Errorf("changed %s: %v", typ.Field(i).Name, err)
		}
	}
	bad := read
	bad.Provenance = nil
	if err := Verify(bad, s, syntheticExpect()); !errors.Is(err, ErrSignature) {
		t.Errorf("dropped provenance: %v", err)
	}
}

// Without the setting a PERMIT holds no new field, so an older reader still takes it.
func TestNoProvenanceAddsNoField(t *testing.T) {
	data, err := Canonical(syntheticPermit())
	if err != nil || bytes.Contains(data, []byte("provenance")) {
		t.Fatalf("%v, %s", err, data)
	}
}
