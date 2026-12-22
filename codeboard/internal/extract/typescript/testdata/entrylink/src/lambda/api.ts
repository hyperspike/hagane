import { APIGatewayProxyEvent, Context } from 'aws-lambda';
import { serve } from '../handlers';

export async function handler(event: APIGatewayProxyEvent, context: Context) {
  serve();
  return { statusCode: 200, body: '' };
}
