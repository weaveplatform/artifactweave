// Feature: `BigInt`
// Expect: "18446744073709551616"

export default () => (2n ** 64n).toString();
