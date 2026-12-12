package jsrun

import (
	"encoding/json"
	"testing"
)

// moduleHarness imports the file RunModule hands it, the way a skill's test
// harness loads a served .mjs.
const moduleHarness = `
import { pathToFileURL } from 'node:url'

const module = await import(pathToFileURL(process.argv[2]).href)
const scenario = JSON.parse(process.argv[3])
console.log(JSON.stringify({
  answer: module.answer,
  greeting: module.greet(scenario.name)
}))
`

// RunModule passes the module's absolute path, and a native import reads its
// exports.
func TestRunModuleImportsTheFixture(t *testing.T) {
	out := RunModule(t, "testdata/module.mjs", moduleHarness, `{"name":"ana"}`)

	var got struct {
		Answer   int    `json:"answer"`
		Greeting string `json:"greeting"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	if got.Answer != 42 {
		t.Errorf("answer = %d, want 42", got.Answer)
	}
	if got.Greeting != "hello ana" {
		t.Errorf("greeting = %q, want hello ana", got.Greeting)
	}
}
