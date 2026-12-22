import { Basket } from "../src";
import { Item } from "../src/index";

function Row(props: { item: Item }) {
  return <li>{props.item.label()}</li>;
}

export function App() {
  const b = new Basket();
  b.add(new Item(5)).show();
  return (
    <ul>
      <Row item={new Item(1)} />
    </ul>
  );
}
