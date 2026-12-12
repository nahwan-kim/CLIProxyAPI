package openai

import (
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestNormalizeImageEditReferences(t *testing.T) {
	cases := map[string]string{
		"input_references": `{"model":"gpt-image-2.6","input_references":[{"type":"image_url","url":"data:a"},{"type":"image_url","url":"data:b"}]}`,
		"image string":     `{"model":"gpt-image-2.6","image":"data:a"}`,
		"image object":     `{"model":"gpt-image-2.6","image":{"image_url":{"url":"data:a"}}}`,
	}
	for name, body := range cases {
		out := normalizeImageEditReferences([]byte(body))
		if got := ojson.GetBytes(out, "images.0.image_url").String(); got != "data:a" {
			t.Fatalf("%s: images.0.image_url = %q, body %s", name, got, out)
		}
	}
	out := normalizeImageEditReferences([]byte(cases["input_references"]))
	if got := ojson.GetBytes(out, "images.1.image_url").String(); got != "data:b" {
		t.Fatalf("second reference lost: %s", out)
	}
	keep := `{"images":[{"image_url":"data:x"}],"input_references":[{"url":"data:y"}]}`
	if string(normalizeImageEditReferences([]byte(keep))) != keep {
		t.Fatal("existing images array must be left untouched")
	}
	none := `{"model":"gpt-image-2.6","prompt":"x"}`
	if string(normalizeImageEditReferences([]byte(none))) != none {
		t.Fatal("body without references must be unchanged")
	}
}

func TestNormalizeImageEditReferencesRemovesConsumedSources(t *testing.T) {
	cases := map[string]string{
		"input_references": `{"model":"m","input_references":[{"url":"data:a"}]}`,
		"image string":     `{"model":"m","image":"data:a"}`,
		"image object":     `{"model":"m","image":{"image_url":{"url":"data:a"}}}`,
	}
	for name, body := range cases {
		out := normalizeImageEditReferences([]byte(body))
		if got := ojson.GetBytes(out, "images.0.image_url").String(); got != "data:a" {
			t.Fatalf("%s: images.0.image_url = %q, body %s", name, got, out)
		}
		for _, source := range []string{"image", "input_references"} {
			if ojson.GetBytes(out, source).Exists() {
				t.Fatalf("%s: %q must be removed, body %s", name, source, out)
			}
		}
		if got := ojson.GetBytes(out, "model").String(); got != "m" {
			t.Fatalf("%s: unrelated field lost: %s", name, out)
		}
	}
	normalized := `{"model":"m","images":[{"image_url":"data:a"}]}`
	if string(normalizeImageEditReferences([]byte(normalized))) != normalized {
		t.Fatal("already-normalized request must be unchanged")
	}
}

func TestNormalizeImageEditReferencesKeepsBothSources(t *testing.T) {
	out := normalizeImageEditReferences([]byte(`{"model":"m","input_references":[{"url":"data:a"}],"image":"data:b"}`))
	if got := ojson.GetBytes(out, "images.0.image_url").String(); got != "data:a" {
		t.Fatalf("images.0 = %q, body %s", got, out)
	}
	if got := ojson.GetBytes(out, "images.1.image_url").String(); got != "data:b" {
		t.Fatalf("image dropped when input_references also present: %s", out)
	}
	for _, source := range []string{"image", "input_references"} {
		if ojson.GetBytes(out, source).Exists() {
			t.Fatalf("%q must be removed: %s", source, out)
		}
	}
}
