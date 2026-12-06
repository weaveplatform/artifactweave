// Feature: TypeScript annotations, interfaces, enums, namespaces and generics
// Expect: ["warn",3]

enum Level {
  Info = "info",
  Warn = "warn",
}

interface Event<T> {
  level: Level;
  payload: T;
}

namespace Util {
  export const len = <T>(xs: T[]): number => xs.length;
}

export default () => {
  const e: Event<number[]> = { level: Level.Warn, payload: [1, 2, 3] };
  return [e.level, Util.len(e.payload)];
};
