import { Command } from 'commander';
import { makeDbCommand } from './db';

const other = new Command('other');
other.addCommand(makeDbCommand());
other.parse();
