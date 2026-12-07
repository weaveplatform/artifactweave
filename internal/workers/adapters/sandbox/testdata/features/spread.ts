// Feature: Array, argument and object spread
// Expect: {"max":3,"list":[0,1,2,3],"merged":{"a":1,"b":2}}

export default () => {
  const nums = [1, 2, 3];
  return {
    max: Math.max(...nums),
    list: [0, ...nums],
    merged: { ...{ a: 1 }, ...{ b: 2 } },
  };
};
