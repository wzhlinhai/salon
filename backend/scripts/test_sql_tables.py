"""Pure unit tests for SQL table ownership parsing (sql_tables.py)."""
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import sql_tables  # noqa: E402


class SQLTablesTests(unittest.TestCase):
    def test_mask_sql_preserves_offsets(self):
        src = "SELECT 'customers' FROM orders -- orders comment\n/* drop table users */ WHERE id = 1"
        masked = sql_tables.mask_sql(src)
        self.assertEqual(len(masked), len(src))
        self.assertNotIn('customers', masked)
        self.assertNotIn('comment', masked)
        self.assertNotIn('drop table', masked)
        self.assertIn('orders', masked)
        self.assertIn('WHERE id = 1', masked)

    def test_statement_tables_ddl_and_references(self):
        sql = """
        CREATE TABLE appointments (
            id uuid PRIMARY KEY,
            customer_id uuid NOT NULL REFERENCES customers(id)
        );
        """
        kind, tables = sql_tables.statement_tables(sql)
        self.assertEqual(kind, 'create_table')
        self.assertEqual(tables, {'appointments', 'customers'})
        self.assertEqual(sql_tables.referenced_tables(sql_tables.mask_sql(sql)), {'customers'})

    def test_statement_tables_unattributable_function(self):
        sql = "CREATE OR REPLACE FUNCTION touch_orders() RETURNS void AS $$ BEGIN END; $$ LANGUAGE plpgsql;"
        kind, tables = sql_tables.statement_tables(sql)
        self.assertEqual(kind, 'all')
        self.assertIsNone(tables)

    def test_query_tables_reads_joins_and_writes(self):
        sql = """
        UPDATE orders o
        SET status = 'closed'
        FROM customers c
        WHERE o.customer_id = c.id;
        """
        self.assertEqual(sql_tables.query_tables(sql), {'orders', 'customers'})

    def test_destructive_tables_distinguishes_insert_from_delete_and_update(self):
        self.assertEqual(sql_tables.destructive_tables("INSERT INTO orders (id) VALUES (1);"), set())
        self.assertEqual(sql_tables.destructive_tables("DELETE FROM customers WHERE id = $1;"), {'customers'})
        self.assertEqual(sql_tables.destructive_tables("UPDATE customers SET name = $1 WHERE id = $2;"), {'customers'})

    def test_do_block_attributes_tables_and_rejects_dynamic_sql(self):
        safe_do = "DO $$ BEGIN UPDATE orders SET note = 'x'; END $$;"
        kind, tables = sql_tables.statement_tables(safe_do)
        self.assertEqual(kind, 'do')
        self.assertEqual(tables, {'orders'})

        dyn_do = "DO $$ BEGIN EXECUTE 'DELETE FROM orders'; END $$;"
        kind, tables = sql_tables.statement_tables(dyn_do)
        self.assertEqual(kind, 'do')
        self.assertIsNone(tables)

    def test_migration_view_names_from_sources(self):
        sources = [
            "CREATE VIEW active_customers AS SELECT id FROM customers;",
            "CREATE MATERIALIZED VIEW IF NOT EXISTS public.daily_summary AS SELECT 1;",
        ]
        self.assertEqual(
            sql_tables.migration_view_names_from_sources(sources),
            {'active_customers', 'daily_summary'},
        )


if __name__ == '__main__':
    unittest.main()
