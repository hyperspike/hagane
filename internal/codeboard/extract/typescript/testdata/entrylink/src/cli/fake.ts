// Imports commander, but addCommand on another object.
import { program } from 'commander';
import { makeDbCommand } from './db';

declare const registry: any;
registry.addCommand(makeDbCommand());
program.parse();
