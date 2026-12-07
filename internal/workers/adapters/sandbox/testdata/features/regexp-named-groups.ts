// Feature: Regular-expression named groups
// Expect: {"major":"7","minor":"161"}

export default () => {
  const m = /(?<major>\d+)\.(?<minor>\d+)/.exec("version 7.161");
  return { major: m?.groups?.major, minor: m?.groups?.minor };
};
