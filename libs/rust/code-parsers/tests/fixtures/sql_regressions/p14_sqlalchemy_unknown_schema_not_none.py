from sqlalchemy import Column, Integer, MetaData, Table
from .ext import EXTERNAL_ARGS, ext_flag

LOCAL_ARGS = {"schema": "runtime"}
BASE = {"comment": "base"}
shared_meta = MetaData(schema="auth")

class LocalArgs(Base):
    __tablename__ = "local_args"
    __table_args__ = LOCAL_ARGS
    id = Column(Integer, primary_key=True)

class OpaqueArgs(Base):
    __tablename__ = "opaque_args"
    __table_args__ = EXTERNAL_ARGS
    id = Column(Integer, primary_key=True)

class DictCallSchema(Base):
    __tablename__ = "dict_call_schema"
    __table_args__ = dict(schema="billing")
    id = Column(Integer, primary_key=True)

class SplatArgs(Base):
    __tablename__ = "splat_args"
    __table_args__ = {**EXTERNAL_ARGS, "comment": "x"}
    id = Column(Integer, primary_key=True)

class SchemaOnlyMixin:
    __table_args__ = {"schema": "shared"}

core_auth = Table("users", shared_meta, Column("id", Integer, primary_key=True))
