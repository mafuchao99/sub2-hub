-- 在线上 sub2api-postgres 容器中执行：创建严格只读账号 sub2_hub_ro
-- 权限仅限 SELECT groups / account_groups / accounts / proxies 四张表，绝不允许任何写入操作。
--
-- 执行命令示例（先将下方 CHANGE_ME_READONLY_PASS 替换为强密码）：
--   docker exec -i sub2api-postgres psql -U postgres -d sub2api < deploy/init-sub2api-readonly.sql

DO $$
DECLARE
  is_super BOOLEAN;
BEGIN
  SELECT rolsuper INTO is_super FROM pg_roles WHERE rolname = 'sub2_hub_ro';
  IF is_super IS TRUE THEN
    RAISE EXCEPTION 'Refusing to configure superuser role sub2_hub_ro as readonly reader';
  END IF;

  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'sub2_hub_ro') THEN
    CREATE ROLE sub2_hub_ro LOGIN PASSWORD 'CHANGE_ME_READONLY_PASS'
      NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION;
  ELSE
    ALTER ROLE sub2_hub_ro NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION;
  END IF;
END
$$;

-- 强制会话级只读 + 查询超时 5 秒，防止拖慢线上 sub2api 主库
ALTER ROLE sub2_hub_ro SET default_transaction_read_only = on;
ALTER ROLE sub2_hub_ro SET statement_timeout = '5000';

-- 先清理全部潜在权限，再仅授予 4 张表的最小只读 SELECT 权限
REVOKE ALL PRIVILEGES ON ALL TABLES IN SCHEMA public FROM sub2_hub_ro;
REVOKE ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA public FROM sub2_hub_ro;
REVOKE ALL ON SCHEMA public FROM sub2_hub_ro;

GRANT USAGE ON SCHEMA public TO sub2_hub_ro;
GRANT SELECT ON TABLE groups, account_groups, accounts, proxies TO sub2_hub_ro;
