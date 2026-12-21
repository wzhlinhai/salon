"""SQL table ownership parser for migration and sqlc query files.

Pure module with no filesystem or subprocess dependencies.
"""
import re

IDENTIFIER = r'(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*)'
QUALIFIED = rf'(?:{IDENTIFIER}\s*\.\s*)?{IDENTIFIER}'
# 这些词出现在 UPDATE 之后时不是表名（ON CONFLICT DO UPDATE SET、ON UPDATE CASCADE 等）。
NOT_TABLES = {'set', 'of', 'nowait', 'skip', 'cascade', 'restrict', 'no', 'action', 'null',
              'default', 'where', 'returning', 'only', 'key', 'share'}
CONTEXT_STATEMENTS = {'create_table', 'alter_table', 'create_index', 'create_policy'}


def mask_sql(source):
    """Blank comments, string literals and dollar-quoted bodies, keeping offsets."""
    chars = list(source)
    size = len(source)
    index = 0
    while index < size:
        if source.startswith('--', index):
            end = source.find('\n', index + 2)
            end = size if end < 0 else end
        elif source.startswith('/*', index):
            end = source.find('*/', index + 2)
            end = size if end < 0 else end + 2
        elif source[index] == "'":
            end = index + 1
            while end < size:
                if source[end] == "'":
                    if end + 1 < size and source[end + 1] == "'":
                        end += 2
                        continue
                    end += 1
                    break
                end += 1
        elif source[index] == '"':
            end = index + 1
            while end < size:
                if source[end] == '"':
                    if end + 1 < size and source[end + 1] == '"':
                        end += 2
                        continue
                    end += 1
                    break
                end += 1
            index = end
            continue
        elif source[index] == '$':
            match = re.match(r'\$[A-Za-z_][A-Za-z0-9_]*\$|\$\$', source[index:])
            if match is None:
                index += 1
                continue
            tag = match.group(0)
            end = source.find(tag, index + len(tag))
            end = size if end < 0 else end + len(tag)
        else:
            index += 1
            continue
        chars[index:end] = ' ' * max(0, end - index)
        index = end
    return ''.join(chars)


def split_statements(source):
    """Split SQL on semicolons outside strings, comments and dollar quotes."""
    statements = []
    start = 0
    size = len(source)
    index = 0
    while index < size:
        if source.startswith('--', index):
            end = source.find('\n', index + 2)
            index = size if end < 0 else end + 1
        elif source.startswith('/*', index):
            end = source.find('*/', index + 2)
            index = size if end < 0 else end + 2
        elif source[index] in ("'", '"'):
            quote = source[index]
            index += 1
            while index < size:
                if source[index] == quote:
                    if index + 1 < size and source[index + 1] == quote:
                        index += 2
                        continue
                    index += 1
                    break
                index += 1
        elif source[index] == '$':
            match = re.match(r'\$[A-Za-z_][A-Za-z0-9_]*\$|\$\$', source[index:])
            if match is None:
                index += 1
                continue
            tag = match.group(0)
            end = source.find(tag, index + len(tag))
            index = size if end < 0 else end + len(tag)
        elif source[index] == ';':
            statements.append((start, index))
            start = index + 1
            index += 1
        else:
            index += 1
    if start < size:
        statements.append((start, size))
    return statements


def strip_leading_space(source):
    """Drop leading whitespace and comments, returning the remaining text."""
    index = 0
    size = len(source)
    while index < size:
        if source[index].isspace():
            index += 1
        elif source.startswith('--', index):
            end = source.find('\n', index + 2)
            index = size if end < 0 else end + 1
        elif source.startswith('/*', index):
            end = source.find('*/', index + 2)
            index = size if end < 0 else end + 2
        else:
            break
    return source[index:]


def normalize_table(token):
    """Strip quotes and a schema prefix from a table reference; None if invalid."""
    parts = []
    index = 0
    size = len(token)
    while True:
        while index < size and token[index].isspace():
            index += 1
        if index >= size:
            return None
        if token[index] == '"':
            index += 1
            value = []
            while index < size:
                if token[index] == '"':
                    if index + 1 < size and token[index + 1] == '"':
                        value.append('"')
                        index += 2
                        continue
                    index += 1
                    break
                value.append(token[index])
                index += 1
            else:
                return None
            parts.append(''.join(value))
        else:
            match = re.match(r'[A-Za-z_][A-Za-z0-9_$]*', token[index:])
            if match is None:
                return None
            parts.append(match.group(0))
            index += match.end()
        while index < size and token[index].isspace():
            index += 1
        if index < size and token[index] == '.':
            index += 1
            continue
        break
    if index < size or not parts:
        return None
    return parts[-1].lower()


def table_token(text):
    """Return the table name at the start of text, or None."""
    match = re.match(rf'\s*(?:ONLY\s+|LATERAL\s+)?({QUALIFIED})', text, re.I)
    if match is None:
        return None
    name = normalize_table(match.group(1))
    return None if name is None or name in NOT_TABLES else name


def table_list(text):
    """Parse a comma-separated table list, stopping at the next SQL clause."""
    cut = re.split(r'(?i)\b(?:TO|FROM|CASCADE|RESTRICT|WHERE|SET|USING|WITH)\b', text, maxsplit=1)[0]
    names = set()
    for item in cut.split(','):
        name = table_token(item)
        if name is None:
            if item.strip():
                return None
        else:
            names.add(name)
    return names


def top_level_keyword(masked, keyword):
    """Find a keyword outside parentheses, strings and quoted identifiers."""
    depth = 0
    size = len(masked)
    index = 0
    wanted = keyword.lower()
    while index < size:
        char = masked[index]
        if char == '"':
            index += 1
            while index < size:
                if masked[index] == '"':
                    if index + 1 < size and masked[index + 1] == '"':
                        index += 2
                        continue
                    index += 1
                    break
                index += 1
        elif char == '(':
            depth += 1
            index += 1
        elif char == ')':
            depth = max(0, depth - 1)
            index += 1
        elif depth == 0 and char.isalpha() and (index == 0 or not (masked[index - 1].isalnum() or masked[index - 1] in '_$')):
            end = index + 1
            while end < size and (masked[end].isalnum() or masked[end] in '_$'):
                end += 1
            if masked[index:end].lower() == wanted:
                return index
            index = end
        else:
            index += 1
    return None


def referenced_tables(masked):
    """Collect tables from REFERENCES clauses anywhere in a statement."""
    names = set()
    for match in re.finditer(rf'(?i)\bREFERENCES\s+({QUALIFIED})', masked):
        name = normalize_table(match.group(1))
        if name is None:
            return None
        names.add(name)
    return names


def write_tables(masked, references=True, inserts=True):
    """Collect tables that a statement writes or defines."""
    names = referenced_tables(masked) if references else set()
    if names is None:
        return None
    patterns = [rf'(?i)\bDELETE\s+FROM\s+(?:ONLY\s+)?({QUALIFIED})']
    if inserts:
        patterns.append(rf'(?i)\bINSERT\s+INTO\s+(?:ONLY\s+)?({QUALIFIED})')
    for pattern in patterns:
        for match in re.finditer(pattern, masked):
            name = normalize_table(match.group(1))
            if name is None:
                return None
            names.add(name)
    for match in re.finditer(rf'(?i)\bUPDATE\s+({QUALIFIED})', masked):
        name = normalize_table(match.group(1))
        if name is None:
            return None
        if name not in NOT_TABLES:
            names.add(name)
    return names


def direct_tables(source):
    """Return tables a statement changes itself, excluding REFERENCES targets."""
    masked = mask_sql(source)
    chars = list(source)
    for match in re.finditer(rf'(?i)\bREFERENCES\s+({QUALIFIED})', masked):
        chars[match.start(1):match.end(1)] = ' ' * (match.end(1) - match.start(1))
    return statement_tables(''.join(chars))[1]


def destructive_tables(source):
    """Return tables a statement deletes from, truncates or updates."""
    masked = mask_sql(source)
    names = write_tables(masked, references=False, inserts=False)
    if names is None:
        return None
    for match in re.finditer(rf'(?i)\bTRUNCATE\s+(?:TABLE\s+)?(?:ONLY\s+)?(.*)', masked):
        listed = table_list(match.group(1))
        if listed is None:
            return None
        names |= listed
    return names


def fragment_tables(source):
    """Return tables named by a SQL fragment, or None when it is unattributable."""
    category, tables = statement_tables(source)
    if category == 'unknown':
        written = write_tables(mask_sql(source))
        queried = query_tables(source)
        if written is None or queried is None:
            return None
        return written | queried
    return tables


# DO 块体里出现这些语句就改由别的对象生效，块体自己查到的表不能代表影响范围。
DO_UNATTRIBUTABLE = (r'(?i)\bEXECUTE\b', r'(?i)\bCREATE\b', r'(?i)\bALTER\b',
                     r'(?i)\bDROP\b', r'(?i)\bGRANT\b', r'(?i)\bREVOKE\b',
                     r'(?i)\bTRUNCATE\b', r'(?i)\bCOMMENT\s+ON\b', r'(?i)\bSECURITY\b',
                     r'(?i)\bSET\s+ROLE\b', r'(?i)\bCALL\b')


def do_body(source):
    """Return a DO statement's dollar-quoted body, or None when it cannot be read."""
    text = strip_leading_space(source)
    match = re.match(r'(?is)DO\b', text)
    if match is None:
        return None
    language = None
    body = None
    rest = text[match.end():]
    while True:
        rest = strip_leading_space(rest)
        if not rest or rest[0] == ';':
            break
        declared = re.match(r'(?is)LANGUAGE\s+', rest)
        if declared is not None:
            rest = strip_leading_space(rest[declared.end():])
            name = re.match(r'"([^"]+)"|([A-Za-z_][A-Za-z0-9_$]*)', rest)
            if name is None:
                return None
            language = (name.group(1) or name.group(2)).lower()
            rest = rest[name.end():]
            continue
        tag = re.match(r'\$[A-Za-z_][A-Za-z0-9_]*\$|\$\$', rest)
        if tag is None or body is not None:
            return None
        end = rest.find(tag.group(0), tag.end())
        if end < 0:
            return None
        body = rest[tag.end():end]
        rest = rest[end + len(tag.group(0)):]
    if body is None or language not in {None, 'plpgsql'}:
        return None
    return body


def do_calls_function(masked):
    """Return True when a PERFORM argument is a function call rather than a literal."""
    for match in re.finditer(r'(?i)\bPERFORM\b', masked):
        rest = masked[match.end():].split(';', 1)[0].strip()
        if re.match(rf'\(*\s*{QUALIFIED}\s*\(', rest):
            return True
    return False


def do_tables(source):
    """Return the tables a DO block's body names, or None when it is unattributable."""
    body = do_body(source)
    if body is None:
        return None
    masked = mask_sql(body)
    if any(re.search(pattern, masked) for pattern in DO_UNATTRIBUTABLE) or do_calls_function(masked):
        return None
    written = write_tables(masked)
    queried = query_tables(masked)
    if written is None or queried is None:
        return None
    return written | queried


def statement_tables(source):
    """Classify one statement and return (category, tables); tables None means all."""
    masked = mask_sql(source)
    code = strip_leading_space(masked)
    if not code.strip():
        return 'empty', set()
    if re.match(r'(?is)CREATE\s+(?:OR\s+REPLACE\s+)?FUNCTION\b', code):
        return 'all', None
    if re.match(r'(?is)DO\b', code):
        return 'do', do_tables(source)
    if re.match(r'(?is)ALTER\s+DEFAULT\s+PRIVILEGES\b', code):
        return 'all', None
    if re.match(r'(?is)(?:DROP\s+FUNCTION|(?:CREATE|ALTER|DROP)\s+VIEW|CREATE\s+(?:OR\s+REPLACE\s+)?RULE)\b', code):
        return 'all', None
    if re.match(r'(?is)(?:GRANT|REVOKE)\b', code):
        position = top_level_keyword(code, 'ON')
        if position is None:
            return 'grant', None
        target = strip_leading_space(code[position + 2:])
        target = re.sub(r'(?is)^TABLE\s+', '', target)
        if re.match(r'(?is)ALL\s+TABLES\s+IN\s+SCHEMA\b', target):
            return 'grant', None
        if re.match(r'(?is)ALL\s+(?:SEQUENCES|FUNCTIONS|PROCEDURES|ROUTINES)\s+IN\s+SCHEMA\b', target):
            return 'grant', set()
        if re.match(r'(?is)(?:SCHEMA|FUNCTION|SEQUENCE|DATABASE|TYPE|LANGUAGE|ROLE|TABLESPACE|DOMAIN)\b', target):
            return 'grant', set()
        return 'grant', table_list(target)
    match = re.match(rf'(?is)CREATE\s+(?:UNLOGGED\s+|TEMP(?:ORARY)?\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?({QUALIFIED})', code)
    if match is not None:
        names = write_tables(code)
        if names is None:
            return 'create_table', None
        name = normalize_table(match.group(1))
        if name is None:
            return 'create_table', None
        names.add(name)
        return 'create_table', names
    match = re.match(rf'(?is)ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?({QUALIFIED})', code)
    if match is not None:
        names = write_tables(code)
        if names is None:
            return 'alter_table', None
        name = normalize_table(match.group(1))
        if name is None:
            return 'alter_table', None
        names.add(name)
        rename = re.search(rf'(?i)\bRENAME\s+TO\s+({QUALIFIED})', code)
        if rename is not None:
            target = normalize_table(rename.group(1))
            if target is None:
                return 'alter_table', None
            names.add(target)
        elif re.search(r'(?i)\bRENAME\s+TO\b', code):
            return 'alter_table', None
        return 'alter_table', names
    match = re.match(rf'(?is)CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?{QUALIFIED}\s+ON\s+(?:ONLY\s+)?({QUALIFIED})', code)
    if match is not None:
        names = write_tables(code)
        if names is None:
            return 'create_index', None
        name = normalize_table(match.group(1))
        if name is None:
            return 'create_index', None
        names.add(name)
        return 'create_index', names
    match = re.match(rf'(?is)(?:CREATE|ALTER|DROP)\s+POLICY\s+{IDENTIFIER}\s+ON\s+({QUALIFIED})', code)
    if match is not None:
        names = write_tables(code)
        if names is None:
            return 'create_policy', None
        name = normalize_table(match.group(1))
        if name is None:
            return 'create_policy', None
        names.add(name)
        referenced = query_tables(code)
        if referenced is None:
            return 'create_policy', None
        names |= referenced
        return 'create_policy', names
    match = re.match(rf'(?is)CREATE\s+(?:OR\s+REPLACE\s+)?(?:CONSTRAINT\s+)?TRIGGER\s+{IDENTIFIER}\b', code)
    if match is not None:
        position = top_level_keyword(code, 'ON')
        if position is None:
            return 'create_trigger', None
        name = table_token(code[position + 2:])
        return 'create_trigger', None if name is None else {name}
    match = re.match(rf'(?is)DROP\s+TRIGGER\s+(?:IF\s+EXISTS\s+)?{IDENTIFIER}\s+ON\s+({QUALIFIED})', code)
    if match is not None:
        name = normalize_table(match.group(1))
        return 'drop_trigger', None if name is None else {name}
    if re.match(r'(?is)DROP\s+TRIGGER\b', code):
        return 'drop_trigger', None
    match = re.match(rf'(?is)DROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?(.*)', code)
    if match is not None:
        return 'drop_table', table_list(match.group(1))
    if re.match(r'(?is)(?:SET|RESET|BEGIN|COMMIT|ROLLBACK|SAVEPOINT|RELEASE|SELECT|WITH|ANALYZE|VACUUM)\b', code):
        return 'neutral', write_tables(code)
    if re.match(r'(?is)(?:DROP\s+(?:INDEX|SEQUENCE|TYPE|ROLE|SCHEMA)|CREATE\s+(?:EXTENSION|SCHEMA|ROLE|SEQUENCE|TYPE|DATABASE)|ALTER\s+(?:SEQUENCE|TYPE|FUNCTION|ROLE|SCHEMA|DATABASE)|COMMENT\s+ON)\b', code):
        return 'neutral', set()
    names = write_tables(code)
    if names is None:
        return 'unknown', None
    if names:
        return 'write', names
    # 认不出的语句可能间接改表，按影响全部表处理。
    return 'unknown', None


def expanded_statements(source):
    """Return (start, end, category, tables) for each statement in a SQL file."""
    result = []
    for start, end in split_statements(source):
        text = source[start:end]
        code = strip_leading_space(text)
        if not code.strip():
            continue
        category, tables = statement_tables(text)
        result.append((start + len(text) - len(code), end, category, tables))
    return result


def name_positions(source):
    """Return the offsets of sqlc `-- name:` lines in a query file."""
    return [match.start() for match in re.finditer(r'(?m)^\s*--\s*name:\s*\S+', source)]


def previous_word(masked, position):
    """Return the word immediately before position."""
    index = position - 1
    while index >= 0 and masked[index].isspace():
        index -= 1
    end = index + 1
    while index >= 0 and (masked[index].isalnum() or masked[index] in '_$'):
        index -= 1
    return masked[index + 1:end].lower()


def enclosing_functions(masked, position):
    """Return the names of function calls whose parentheses enclose position."""
    stack = []
    index = 0
    while index < position:
        char = masked[index]
        if char == '"':
            index += 1
            while index < position:
                if masked[index] == '"':
                    if index + 1 < position and masked[index + 1] == '"':
                        index += 2
                        continue
                    index += 1
                    break
                index += 1
        elif char == '(':
            stack.append(previous_word(masked, index))
            index += 1
        elif char == ')':
            if stack:
                stack.pop()
            index += 1
        else:
            index += 1
    return stack


def top_level_words(source):
    """Return (word, start, end) outside parentheses and quoted identifiers."""
    words = []
    depth = 0
    index = 0
    size = len(source)
    while index < size:
        char = source[index]
        if char == '"':
            index += 1
            while index < size:
                if source[index] == '"':
                    if index + 1 < size and source[index + 1] == '"':
                        index += 2
                        continue
                    index += 1
                    break
                index += 1
        elif char == '(':
            depth += 1
            index += 1
        elif char == ')':
            depth = max(0, depth - 1)
            index += 1
        elif depth == 0 and char.isalpha():
            end = index + 1
            while end < size and (source[end].isalnum() or source[end] in '_$'):
                end += 1
            words.append((source[index:end].upper(), index, end))
            index = end
        else:
            index += 1
    return words


def split_top_level(source, separator=','):
    """Split on separator outside parentheses and quoted identifiers."""
    parts = []
    depth = 0
    start = 0
    index = 0
    size = len(source)
    while index < size:
        char = source[index]
        if char == '"':
            index += 1
            while index < size:
                if source[index] == '"':
                    if index + 1 < size and source[index + 1] == '"':
                        index += 2
                        continue
                    index += 1
                    break
                index += 1
        elif char == '(':
            depth += 1
            index += 1
        elif char == ')':
            depth = max(0, depth - 1)
            index += 1
        elif depth == 0 and char == separator:
            parts.append(source[start:index])
            start = index + 1
            index += 1
        else:
            index += 1
    parts.append(source[start:])
    return parts


FROM_END = {'WHERE', 'GROUP', 'ORDER', 'LIMIT', 'OFFSET', 'UNION', 'INTERSECT',
            'EXCEPT', 'WINDOW', 'RETURNING', 'FOR', 'FETCH'}


def from_clause(source):
    """Cut a FROM clause before its next top-level clause."""
    for word, start, _ in top_level_words(source):
        if word in FROM_END:
            return source[:start]
    return source


def resolve_source_item(item, function_parens=True):
    """Resolve the first table of one FROM/JOIN/USING item."""
    item = item.strip()
    item = re.sub(r'(?is)^ONLY\s+', '', item)
    if item.startswith('(') or re.match(r'(?is)^LATERAL\s*\(', item):
        return 'subquery'
    item = re.sub(r'(?is)^LATERAL\s+', '', item)
    match = re.match(rf'({QUALIFIED})', item)
    if match is None:
        return 'unresolved'
    if function_parens and item[match.end():].lstrip().startswith('('):
        return 'function'
    name = normalize_table(match.group(1))
    if name is None:
        return 'unresolved'
    return None if name in NOT_TABLES else name


def add_source_list(text, tables):
    """Add comma-separated FROM/USING items; return False when unresolved."""
    for item in split_top_level(from_clause(text)):
        name = resolve_source_item(item)
        if name == 'subquery':
            continue
        if name in {'function', 'unresolved'}:
            return False
        if name is not None:
            tables.add(name)
    return True


def query_tables(source):
    """Return tables read or written by a query; None when a FROM item is unknown."""
    masked = mask_sql(source)
    tables = set()
    pattern = rf'(?i)\b(FROM|JOIN|INTO|UPDATE|DELETE\s+FROM)\b\s*'
    for match in re.finditer(pattern, masked):
        keyword = ' '.join(match.group(1).upper().split())
        if keyword == 'FROM' and any(
                name in {'extract', 'substring', 'trim', 'overlay', 'position'}
                for name in enclosing_functions(masked, match.start())):
            continue
        if keyword == 'FROM' and previous_word(masked, match.start()) == 'distinct':
            continue
        if keyword == 'UPDATE' and previous_word(masked, match.start()) in {'do', 'for', 'no', 'key'}:
            continue
        rest = masked[match.end():]
        if keyword == 'FROM':
            if not add_source_list(rest, tables):
                return None
        elif keyword in {'JOIN', 'INTO', 'UPDATE', 'DELETE FROM'}:
            name = resolve_source_item(rest, function_parens=keyword != 'INTO')
            if name == 'subquery':
                continue
            if name in {'function', 'unresolved'}:
                return None
            if name is not None:
                tables.add(name)
        if keyword == 'DELETE FROM':
            words = top_level_words(rest)
            for word, start, _ in words:
                if word == 'USING':
                    if not add_source_list(rest[start + len('USING'):], tables):
                        return None
                    break
                if word in FROM_END:
                    break
    return tables


def enclosing_statement(statements, position):
    """Return the (start, end, category, tables) statement containing position."""
    for statement in statements:
        if statement[0] <= position < statement[1]:
            return statement
    return None


def migration_entry_tables(entry, source, statements):
    """Return a migration entry's tables, or None when they cannot be determined."""
    position = source.find(entry['original'])
    if position < 0:
        return None
    tables = fragment_tables(entry['original'])
    if tables is None:
        return None
    enclosing = enclosing_statement(statements, position)
    if enclosing is not None:
        if enclosing[3] is None:
            return tables or None
        tables |= enclosing[3]
    else:
        contexts = [(start, names) for start, _, category, names in statements
                    if category in CONTEXT_STATEMENTS and start <= position]
        if contexts:
            _, context = max(contexts, key=lambda item: item[0])
            if context is None:
                return None
            tables |= context
    return tables or None


def migration_entry_destructive(entry, source, statements):
    """Return tables a migration entry's own statement deletes from or updates."""
    position = source.find(entry['original'])
    if position < 0:
        return None
    enclosing = enclosing_statement(statements, position)
    return destructive_tables(source[enclosing[0]:enclosing[1]] if enclosing else entry['original'])


def query_entry_source(entry, source, positions):
    """Return the SQL text of a query entry, or None when it is not found."""
    position = source.find(entry['original'])
    if position < 0:
        return None
    starts = [start for start in positions if start <= position]
    if not starts:
        return None
    ends = [end for end in positions if end > position]
    return source[max(starts):min(ends) if ends else len(source)]


def query_entry_tables(entry, source, positions, views=frozenset()):
    """Return a query entry's tables, or None when they cannot be determined."""
    text = query_entry_source(entry, source, positions)
    if text is None:
        return None
    tables = query_tables(text)
    if tables is None or tables & views:
        return None
    return tables or None




def migration_view_names_from_sources(sources):
    """Return every view name created anywhere in the migration SQL sources."""
    names = set()
    for source in sources:
        masked = mask_sql(source)
        for match in re.finditer(
                rf'(?i)\bCREATE\s+(?:OR\s+REPLACE\s+)?(?:MATERIALIZED\s+)?VIEW\s+(?:IF\s+NOT\s+EXISTS\s+)?({QUALIFIED})',
                masked):
            name = normalize_table(match.group(1))
            if name is not None:
                names.add(name)
    return names
