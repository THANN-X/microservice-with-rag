#!/bin/bash
set -e

# ทำงานครั้งเดียวตอน volume ของ Postgres ยังว่าง (image postgres รันไฟล์ใน /docker-entrypoint-initdb.d ให้เอง)
# volume ที่มีข้อมูลแล้วจะไม่รันไฟล์นี้อีก → แก้ไฟล์นี้ไม่มีผลกับฐานข้อมูลที่สร้างไปแล้ว
#
# WARNING: ถ้าไฟล์นี้ล้มกลางทาง Docker จะ restart container ให้ แล้ว image เห็นว่า volume ไม่ว่าง จึงไม่ทำต่อ
#          healthcheck ของ db (docker-compose.yml) จะแดง ดูว่าขาดอะไรได้จาก docker compose logs db
#          ซ่อมโดยไม่ต้องลบ volume: แก้ .env ให้ถูก แล้วรันไฟล์นี้ซ้ำเอง มันสร้างเฉพาะของที่ยังขาด
#            docker compose up -d db
#            docker compose exec db bash /docker-entrypoint-initdb.d/init-multiple-dbs.sh
#          (prod ใส่ -f docker-compose.yml -f docker-compose.prod.yml ด้วย)
# NOTE: รันซ้ำไม่เปลี่ยนรหัสผ่านของ user ที่มีอยู่แล้ว

# รับชื่อ Database หลายๆ ตัวจาก Environment Variable (คั่นด้วย ,)
if [ -n "$POSTGRES_MULTIPLE_DATABASES" ]; then
    echo "Multiple database creation requested: $POSTGRES_MULTIPLE_DATABASES"

    # วนลูปสร้าง Database ทีละตัว
    for db in $(echo $POSTGRES_MULTIPLE_DATABASES | tr ',' ' '); do
        echo "  Creating database '$db' if it does not exist"
        # WHY \gexec? Postgres ไม่มี CREATE DATABASE IF NOT EXISTS → ให้ SELECT สร้างคำสั่งเฉพาะตอนที่ยังไม่มี แล้ว \gexec รันให้
        # WHY %I? ใส่ quote ให้ชื่อ → ชื่อที่มีขีดอย่าง pay-db ไม่ทำให้คำสั่งพัง
        psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" -v db="$db" <<-'EOSQL'
            SELECT format('CREATE DATABASE %I', :'db')
            WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = :'db')
            \gexec
            GRANT ALL PRIVILEGES ON DATABASE :"db" TO CURRENT_USER;
EOSQL
    done
    echo "Multiple databases ready"
fi

# สร้าง user ที่ service ใช้ต่อ DB (APP_DB_USER) แยกจาก superuser
# WHY ต้องสร้างเอง? image postgres สร้างให้แค่ POSTGRES_USER
#     ถ้า .env ตั้ง APP_DB_USER เป็นชื่ออื่น service ทุกตัวจะเจอ "password authentication failed" บน server ใหม่
# WHY ไม่ใช้ superuser ไปเลย? ถ้า service ถูกเจาะ ผู้โจมตีได้แค่สิทธิ์ในฐานข้อมูลของแอป
#     ลบฐานข้อมูลอื่น สร้าง user ใหม่ หรือรันคำสั่งระดับระบบไม่ได้
# WHY ส่งชื่อกับรหัสผ่านเป็นตัวแปรของ psql (:'app_user')? psql ใส่ quote ให้เอง
#     รหัสผ่านที่มีเครื่องหมาย ' หรือ $ จึงไม่ทำให้คำสั่งพังหรือกลายเป็นคำสั่งอื่น
if [ -n "$APP_DB_USER" ] && [ "$APP_DB_USER" != "$POSTGRES_USER" ]; then
    if [ -z "$APP_DB_PASSWORD" ]; then
        echo "APP_DB_PASSWORD is required to create APP_DB_USER '$APP_DB_USER'" >&2
        exit 1
    fi
    echo "Creating application user '$APP_DB_USER'"
    psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" \
        -v app_user="$APP_DB_USER" -v app_password="$APP_DB_PASSWORD" <<-'EOSQL'
        SELECT format('CREATE ROLE %I LOGIN PASSWORD %L', :'app_user', :'app_password')
        WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = :'app_user')
        \gexec
EOSQL

    for db in $(echo $POSTGRES_MULTIPLE_DATABASES | tr ',' ' '); do
        echo "  Granting '$APP_DB_USER' access to '$db'"
        # CREATE บน schema public: GORM AutoMigrate สร้างตารางเอง (Postgres 15+ ไม่ให้ทุกคนสร้างใน public แล้ว)
        # ตารางที่สร้างจะเป็นของ APP_DB_USER จึงแก้ตารางของตัวเองได้ครบ โดยไม่ต้องเป็นเจ้าของฐานข้อมูล
        psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$db" \
            -v app_user="$APP_DB_USER" -v db="$db" <<-'EOSQL'
            GRANT CONNECT, TEMPORARY ON DATABASE :"db" TO :"app_user";
            GRANT USAGE, CREATE ON SCHEMA public TO :"app_user";
EOSQL
    done
fi
