import { serve } from '../handlers';

export const command = 'status';
export function handler() {
  serve();
}
