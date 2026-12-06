// Feature: Optional chaining
// Expect: ["deep",null,null]

type Node = { child?: Node; name?: string; get?: () => string };

export default () => {
  const tree: Node = { child: { child: { name: "deep" } } };
  const missing = undefined as Node | undefined;
  return [tree.child?.child?.name, missing?.child?.name ?? null, tree.get?.() ?? null];
};
