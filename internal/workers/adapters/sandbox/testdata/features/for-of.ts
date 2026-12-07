// Feature: `for…of` over arrays, strings and iterables
// Expect: "1,2,3|h,i|k=v"

export default () => {
  const out: string[] = [];
  const nums: number[] = [];
  for (const n of [1, 2, 3]) nums.push(n);
  out.push(nums.join(","));
  const chars: string[] = [];
  for (const c of "hi") chars.push(c);
  out.push(chars.join(","));
  for (const [k, v] of new Map([["k", "v"]])) out.push(`${k}=${v}`);
  return out.join("|");
};
