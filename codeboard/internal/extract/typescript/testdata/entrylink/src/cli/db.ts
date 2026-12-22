import { Command } from 'commander';
import { migrate } from '../handlers';

export function makeDbCommand() {
  const db = new Command('db');
  db.command('migrate').action(migrate);
  return db;
}
