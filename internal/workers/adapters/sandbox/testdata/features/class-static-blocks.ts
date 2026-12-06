// Feature: Class static blocks
// Expect: "ready"

class Registry {
  static state: string;
  static {
    Registry.state = "ready";
  }
}

export default () => Registry.state;
