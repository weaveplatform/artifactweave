// Feature: `Set`
// Expect: [3,true,[1,2,3]]

export default () => {
  const s = new Set([1, 2, 2, 3]);
  return [s.size, s.has(2), [...s]];
};
