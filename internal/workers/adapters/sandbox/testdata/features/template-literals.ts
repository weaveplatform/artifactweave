// Feature: Template literals and tagged templates
// Expect: ["1 + 2 = 3","a|b:1"]

function tag(strings: TemplateStringsArray, ...values: unknown[]): string {
  return `${strings.raw.join("|")}:${values.length}`;
}

export default () => {
  const a = 1;
  const b = 2;
  return [`${a} + ${b} = ${a + b}`, tag`a${0}b`];
};
