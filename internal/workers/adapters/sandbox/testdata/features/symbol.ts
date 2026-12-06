// Feature: `Symbol` and custom iterators
// Expect: ["symbol",[1,2]]

const pair = {
  *[Symbol.iterator]() {
    yield 1;
    yield 2;
  },
};

export default () => [typeof Symbol("id"), [...pair]];
