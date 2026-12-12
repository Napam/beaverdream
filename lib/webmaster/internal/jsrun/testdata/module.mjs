// A tiny module for RunModule's test. It has no side effects and no imports,
// so a harness can load it anywhere.
export const answer = 42

export function greet(name) {
  return `hello ${name}`
}
