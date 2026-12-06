// Feature: Destructuring with defaults and rest
// Expect: {"a":1,"b":5,"rest":{"c":3},"first":"x","others":["y","z"]}

type Input = { a: number; b?: number; c: number };

export default () => {
  const input: Input = { a: 1, c: 3 };
  const { a, b = 5, ...rest } = input;
  const [first, ...others] = ["x", "y", "z"];
  return { a, b, rest, first, others };
};
