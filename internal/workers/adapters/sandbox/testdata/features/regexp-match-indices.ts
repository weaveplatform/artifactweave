// Feature: Regular-expression match indices (the `d` flag)
// Refused: The regular expression flag "d" is not available in the configured target environment ("es2022" + 2 overrides)

export default () => /b/d.exec("abc")?.indices;
