// Feature: `using` and `await using` declarations
// Expect: ["body","disposed","async body","async disposed"]

export default async () => {
  const log: string[] = [];
  {
    using res = { [Symbol.dispose]: () => log.push("disposed") };
    log.push("body");
  }
  {
    await using res = {
      [Symbol.asyncDispose]: async () => {
        log.push("async disposed");
      },
    };
    log.push("async body");
  }
  return log;
};
