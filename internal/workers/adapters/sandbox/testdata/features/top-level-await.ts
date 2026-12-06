// Feature: Top-level `await`
// Refused: Top-level await is currently not supported with the "cjs" output format

const config = await Promise.resolve({ ready: true });

export default () => config.ready;
