-- 在线上 postgres 容器中执行：为 sub2-hub 创建独立最小权限应用账号与独立数据库
-- 绝不使用 postgres 超级用户运行应用，与 new_api 库完全权限隔离。
--
-- 执行命令示例（先将下方 CHANGE_ME_APP_PG_PASSWORD 替换为强密码）：
--   docker exec -i postgres psql -U postgres < deploy/init-sub2-hub.sql

DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'sub2_hub_app') THEN
    CREATE ROLE sub2_hub_app LOGIN PASSWORD 'CHANGE_ME_APP_PG_PASSWORD' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
  END IF;
END
$$;

SELECT 'CREATE DATABASE sub2_hub OWNER sub2_hub_app'
WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'sub2_hub')\gexec

REVOKE ALL ON DATABASE sub2_hub FROM PUBLIC;
GRANT ALL PRIVILEGES ON DATABASE sub2_hub TO sub2_hub_app;
