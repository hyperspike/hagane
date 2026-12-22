export async function ALL({ params }) {
  return new Response(params.id);
}
