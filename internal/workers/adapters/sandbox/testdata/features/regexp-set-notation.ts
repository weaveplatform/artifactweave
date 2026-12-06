// Feature: Regular-expression set notation (the `v` flag)
// Refused: The regular expression flag "v" is not available in the configured target environment ("es2022" + 2 overrides)

export default () => /[\p{L}--[a-z]]/v.test("A");
