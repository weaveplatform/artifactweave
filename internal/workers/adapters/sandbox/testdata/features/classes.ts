// Feature: Classes, inheritance, `super` and static members
// Expect: "Rex says woof after a sound (2 animals)"

class Animal {
  static count = 0;
  constructor(protected name: string) {
    Animal.count++;
  }
  speak(): string {
    return "a sound";
  }
}

class Dog extends Animal {
  override speak(): string {
    return `${this.name} says woof after ${super.speak()}`;
  }
}

export default () => {
  new Animal("Cat");
  const dog = new Dog("Rex");
  return `${dog.speak()} (${Animal.count} animals)`;
};
