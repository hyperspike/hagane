import { gql } from "@apollo/client";
import { ITEM_FIELDS } from "./fragments";

export const GET_CART = gql`
  query GetCart($id: ID!) {
    cart(id: $id) {
      id
      items { ...ItemFields }
      couponCode
      __typename
    }
    search(text: "x") {
      ... on Item { sku }
    }
  }
  ${ITEM_FIELDS}
`;

export const ADD = gql(`
  mutation AddItem { addItem(cartID: "1", sku: "a") { total } }
`);
