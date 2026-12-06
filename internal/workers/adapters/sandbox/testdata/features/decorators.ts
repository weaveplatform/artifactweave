// Feature: Decorators
// Expect: "decorated"

function label(value: { label?: string }, context: ClassDecoratorContext) {
  context.addInitializer(() => {
    value.label = "decorated";
  });
}

@label
class Thing {
  static label: string;
}

export default () => Thing.label;
