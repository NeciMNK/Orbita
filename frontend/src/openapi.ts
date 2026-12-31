// Extracts a list of operations from api/openapi.yaml.
//
// It is no YAML parser: it relies on the layout of that one file, namely two spaces of
// indentation, one-line summaries and paths in a top-level "paths" block. That avoids a
// dependency for a page that needs three fields per operation.

export interface Operation {
  method: string;
  path: string;
  summary: string;
}

const METHOD_PATTERN = /^ {4}(get|post|put|patch|delete):\s*$/;

/** Lists the operations in the order of the file. */
export function parseOperations(yaml: string): Operation[] {
  const operations: Operation[] = [];
  let inPaths = false;
  let path = '';
  let current: Operation | undefined;
  for (const line of yaml.split(/\r?\n/)) {
    if (/^\S/.test(line)) {
      inPaths = line.startsWith('paths:');
      current = undefined;
    }
    if (!inPaths) continue;
    const pathMatch = /^ {2}(\/\S*):\s*$/.exec(line);
    const methodMatch = METHOD_PATTERN.exec(line);
    const summaryMatch = /^ {6}summary: (.+)$/.exec(line);
    if (pathMatch) {
      path = pathMatch[1];
      current = undefined;
    } else if (methodMatch) {
      current = { method: methodMatch[1].toUpperCase(), path, summary: '' };
      operations.push(current);
    } else if (current && summaryMatch) {
      current.summary = summaryMatch[1].replace(/^(["'])(.*)\1$/, '$2');
    }
  }
  return operations;
}
